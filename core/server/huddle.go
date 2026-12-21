package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/muthuishere/huddle-next/personas"
	"github.com/muthuishere/huddle-next/room"
	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/huddleroom"
)

// Huddle is Karya's core way to discuss: a room of huddle personas
// (builtin, ~/.huddle and the repo's own) deliberates a question over
// rounds of why-chains, votes, and the owner persona resolves it. Each
// persona speaks through the session's own model.

// defaultOwner decides when the caller names no owner.
const defaultOwner = "arasan"

// maxRoom caps the personas picked automatically for a question.
const maxRoom = 4

// llmSpeaker answers persona turns and votes with one tool-free call each.
type llmSpeaker struct {
	p    Provider
	http *http.Client
}

// speaker is a huddle's voice on p, metered under session.
func (e *Toolnexus) speaker(session string, p Provider) llmSpeaker {
	return llmSpeaker{p: p, http: e.oneShot(session, roleHuddle, p)}
}

func (s llmSpeaker) ask(ctx context.Context, system, user string, out any) error {
	var last error
	for try := 0; try < 2; try++ {
		c := tn.CreateClient(tn.ClientOptions{BaseURL: s.p.BaseURL, Style: s.p.Style, Model: s.p.Model,
			APIKeyEnv: s.p.KeyEnv, APIKey: s.p.apiKey(), Headers: s.p.Headers, SystemPrompt: system, MaxTurns: 1, HTTPClient: s.http})
		res, err := c.Run(ctx, user, nil)
		if err != nil {
			return err
		}
		if last = decodeJSONObject(res.Text, out); last == nil {
			return nil
		}
		user += "\n\nYour last reply was not the JSON object asked for. Reply with only that JSON object."
	}
	return last
}

// decodeJSONObject reads the first {...} in text (models wrap JSON in prose or fences).
func decodeJSONObject(text string, out any) error {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return errors.New("no JSON object in reply")
	}
	return json.Unmarshal([]byte(text[i:j+1]), out)
}

func trailText(tr []room.RoundTrail) string {
	if len(tr) == 0 {
		return "(nobody has spoken yet)"
	}
	b, _ := json.Marshal(tr)
	return string(b)
}

func (s llmSpeaker) Turn(ctx context.Context, r huddleroom.TurnRequest) (huddleroom.TurnReply, error) {
	var v struct {
		Stance string   `json:"stance"`
		Whys   []string `json:"whys"`
	}
	user := fmt.Sprintf("Question for the room: %s\n\nRound %d. What has been said so far (JSON):\n%s\n\n"+
		"Speak as yourself. Answer with a JSON object {\"stance\": one sentence, \"whys\": [at least %d reasons, each one asking why of the previous until you reach a root cause]}. Respond to the others where you disagree.",
		r.Question, r.Round, trailText(r.Trail), r.MinWhys)
	err := s.ask(ctx, r.Brief, user, &v)
	return huddleroom.TurnReply{Stance: v.Stance, Whys: v.Whys}, err
}

func (s llmSpeaker) Vote(ctx context.Context, r huddleroom.VoteRequest) (huddleroom.VoteReply, error) {
	var v struct {
		Position   string  `json:"position"`
		Confidence float64 `json:"confidence"`
		Reason     string  `json:"reason"`
	}
	user := fmt.Sprintf("Question for the room: %s\n\nThe full discussion (JSON):\n%s\n\n"+
		"Cast your final vote as a JSON object {\"position\": the option you back, short and concrete, \"confidence\": 0..1, \"reason\": one sentence}.",
		r.Question, trailText(r.Trail))
	err := s.ask(ctx, r.Brief, user, &v)
	return huddleroom.VoteReply{Position: v.Position, Confidence: v.Confidence, Reason: v.Reason}, err
}

// pickRoom chooses the owner plus the personas that best match the question.
func pickRoom(r *personas.Roster, question, owner string) []string {
	ids := []string{owner}
	for _, m := range personas.Find(r, question) {
		if len(ids) >= maxRoom {
			break
		}
		if m.Selectable && m.ID != owner {
			ids = append(ids, m.ID)
		}
	}
	for _, p := range r.Personas { // too few matches: fill with selectable voices
		if len(ids) >= 3 {
			break
		}
		if p.Selectable && p.ID != owner && !contains(ids, p.ID) {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// huddleTool runs a room inside a turn, on the turn's model. Each persona
// turn and vote is reported under the huddle call as it happens.
func (e *Toolnexus) huddleTool() tn.Tool {
	return tn.Tool{
		Name: "huddle",
		Description: "Discuss a decision with a room of expert personas (huddle). They argue over 3-5 rounds, vote, and the owner persona decides. " +
			"Use for design choices, trade-offs and plans worth a second opinion. Returns the decision, the votes and the reasoning.",
		InputSchema: tn.JSONSchema{"type": "object", "required": []any{"question"}, "properties": map[string]any{
			"question": map[string]any{"type": "string", "description": "the decision to make, answerable"},
			"personas": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "persona ids (optional; picked from the question)"},
			"owner":    map[string]any{"type": "string", "description": "the deciding persona (default arasan)"},
			"rounds":   map[string]any{"type": "integer", "description": "3..5, default 3"},
		}},
		Source: tn.SourceCustom,
		Hints:  &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ctx := context.Background()
			var ti *turnInfo
			if tc != nil && tc.Ctx != nil {
				ctx = tc.Ctx
				ti, _ = ctx.Value(turnKey{}).(*turnInfo)
			}
			p, session := e.provider, ""
			if ti != nil {
				p, session = ti.p, ti.session
			}
			r, err := personas.ResolveDefault(e.root)
			if err != nil {
				return tn.ToolResult{Output: "personas: " + err.Error(), IsError: true}, nil
			}
			q := str2(args, "question")
			owner := str2(args, "owner")
			if owner == "" {
				owner = defaultOwner
			}
			var ids []string
			if xs, ok := args["personas"].([]any); ok {
				for _, x := range xs {
					if s, ok := x.(string); ok && s != "" {
						ids = append(ids, s)
					}
				}
			}
			if len(ids) == 0 {
				ids = pickRoom(r, q, owner)
			} else if !contains(ids, owner) {
				ids = append([]string{owner}, ids...)
			}
			rounds := 0
			if f, ok := args["rounds"].(float64); ok {
				rounds = int(f)
			}
			var parent string
			if tc != nil {
				parent = tc.CallID
			}
			emit := func(ev huddleroom.Event) {
				if ti == nil || ti.h.OnChild == nil {
					return
				}
				c := ChildEvent{Parent: parent, Agent: "huddle", Kind: "tool_result"}
				switch {
				case ev.Turn != nil:
					c.Tool, c.ID = ev.Turn.Persona, fmt.Sprintf("%s-r%d", ev.Turn.Persona, ev.Turn.Round)
					c.Output = fmt.Sprintf("round %d: %s\n  why: %s", ev.Turn.Round, ev.Turn.Stance, strings.Join(ev.Turn.Why, " → "))
				case ev.Vote != nil:
					c.Tool, c.ID = ev.Vote.Persona, ev.Vote.Persona+"-vote"
					c.Output = fmt.Sprintf("votes %q (%.0f%%): %s", ev.Vote.Position, ev.Vote.Confidence*100, ev.Vote.Reason)
				default:
					return
				}
				ti.h.OnChild(c)
			}
			v, err := huddleroom.Run(ctx, e.speaker(session, p), huddleroom.Options{
				ID: fmt.Sprintf("karya-%d", time.Now().UnixNano()), Question: q, Owner: owner,
				Personas: ids, Rounds: rounds, Roster: r,
			}, emit)
			if err != nil {
				return tn.ToolResult{Output: err.Error(), IsError: true}, nil
			}
			return tn.ToolResult{Output: verdictText(v)}, nil
		},
	}
}

func verdictText(v room.Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Huddle %s: %s\nDecision: %s\n", v.Status, v.Question, v.Decision)
	if v.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", v.Summary)
	}
	fmt.Fprintf(&b, "Room: %s (owner %s), %d rounds\nVotes:\n", strings.Join(v.Personas, ", "), v.Owner, v.Rounds)
	for _, vt := range v.Votes {
		fmt.Fprintf(&b, "- %s: %s (%.0f%%) — %s\n", vt.Persona, vt.Position, vt.Confidence*100, vt.Reason)
	}
	if v.Status != "decided" {
		fmt.Fprintf(&b, "Escalated: %+v\n", v.Escalation)
	}
	return b.String()
}

// queryPersonas lists every persona Karya can seat, with its layers.
func queryPersonas(s *Server, ctx context.Context, _, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", fmt.Errorf("engine not ready")
	}
	r, err := personas.ResolveDefault(e.root)
	if err != nil {
		return "", err
	}
	var lines []string
	if strings.TrimSpace(arg) != "" {
		for _, m := range personas.Find(r, arg) {
			lines = append(lines, fmt.Sprintf("%-14s %s (score %d)", m.ID, m.Title, m.Score))
		}
	} else {
		for _, p := range r.Personas {
			if !p.Selectable {
				continue
			}
			lines = append(lines, fmt.Sprintf("%-14s %s", p.ID, p.Title))
		}
		sort.Strings(lines)
	}
	if len(lines) == 0 {
		return "no personas match", nil
	}
	return strings.Join(lines, "\n"), nil
}
