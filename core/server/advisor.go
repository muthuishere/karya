package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"

	"github.com/muthuishere/karya/core/providers"
)

// The advisor is a read-only senior reviewer the main agent consults before
// committing to an approach, when stuck, and before calling work done. It
// runs on a stronger model when one is configured (KARYA_ADVISOR_MODEL, or
// `model:` in an advisor.md agent file) and reads the session's transcript,
// so the main agent does not have to restate everything it has seen.

const (
	advisorName = "advisor"
	advisorDoes = "read-only senior reviewer on a stronger model; sees this session's transcript. Consult it before committing to an approach or design, when stuck, and before declaring work done; ask a specific question"
	advisorSoul = `You are Karya's advisor: a senior engineer reviewing another agent's work. You are read-only; never change anything.
You get the session transcript so far and the agent's question. Check the claims that matter against the code with your tools rather than trusting the transcript.
Reply briefly and concretely: your recommendation first, then the risks or mistakes you see (with paths and line numbers), then what to verify. If the plan is sound, say so in one line. Do not restate the transcript.`

	// advisorTranscript is how much of the transcript (characters, newest
	// kept) goes with an advisor question.
	advisorTranscript = 80_000
	// advisorToolOut clips each tool result in that transcript.
	advisorToolOut = 600
)

// optionsFor is the sub-agent options for ty: the turn's, on ty's own model
// when it has one that resolves to an API provider.
func (e *Toolnexus) optionsFor(ty subagentType) func(*tn.ToolContext) agents.Options {
	if ty.Model == "" {
		return func(tc *tn.ToolContext) agents.Options {
			return limitChild(e.childOptionsAs(ty.Name, tc), tc, e.turnProvider(tc))
		}
	}
	return func(tc *tn.ToolContext) agents.Options {
		o := e.childOptionsAs(ty.Name, tc)
		p, err := e.childProvider(ty)
		if err != nil {
			log.Printf("karyad: %s sub-agent: %v; using the turn's model", ty.Name, err)
			return limitChild(o, tc, e.turnProvider(tc))
		}
		o.LLM = &agents.LLMOptions{BaseURL: p.BaseURL, Style: p.Style, Model: p.Model, APIKey: p.apiKey()}
		session := ""
		if tc != nil && tc.Ctx != nil {
			if ti, _ := tc.Ctx.Value(turnKey{}).(*turnInfo); ti != nil {
				session = ti.session
			}
		}
		o.Transport = e.childTransport(p, session, roleChild)
		return limitChild(o, tc, p)
	}
}

// childProvider is the API provider of ty's own model.
func (e *Toolnexus) childProvider(ty subagentType) (Provider, error) {
	reg := e.Registry()
	if reg == nil {
		return Provider{}, fmt.Errorf("model %s needs a provider config", ty.Model)
	}
	p, err := e.fromRef(reg, ty.Model)
	if err == nil && p.kind() != providers.KindHTTP {
		err = errors.New("not an API model")
	}
	if err != nil {
		return Provider{}, fmt.Errorf("model %s unusable (%w)", ty.Model, err)
	}
	return p, nil
}

// turnProvider is the provider of the turn a tool call belongs to.
func (e *Toolnexus) turnProvider(tc *tn.ToolContext) Provider {
	if tc != nil && tc.Ctx != nil {
		if ti, _ := tc.Ctx.Value(turnKey{}).(*turnInfo); ti != nil {
			return ti.p
		}
	}
	return e.provider
}

// advisorPrompt puts the session transcript in front of the question.
func (e *Toolnexus) advisorPrompt(tc *tn.ToolContext, question string) string {
	var ti *turnInfo
	if tc != nil && tc.Ctx != nil {
		ti, _ = tc.Ctx.Value(turnKey{}).(*turnInfo)
	}
	if ti == nil || ti.session == "" {
		return question
	}
	var msgs []any
	if live := ti.live.Load(); live != nil {
		msgs = *live // the running turn included
	} else if e.store != nil {
		msgs, _ = e.store.Get(ti.session)
	}
	if len(msgs) == 0 {
		return question
	}
	t := renderTranscript(msgs)
	if len(t) > advisorTranscript {
		at := len(t) - advisorTranscript
		for at < len(t) && !utf8.RuneStart(t[at]) { // never split a character
			at++
		}
		t = "[earlier part cut]\n" + t[at:]
	}
	return "<transcript>\n" + t + "\n</transcript>\n\nThe agent working in this session asks:\n" + question
}

// watchMessages keeps the messages of each model call of the turn on ti, so
// an advisor consulted mid-turn sees the user's current request and the
// work done since: the store is written only when the turn ends.
func (ti *turnInfo) watchMessages(hk *tn.Hooks) {
	prev := hk.BeforeLLM
	hk.BeforeLLM = func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
		msgs := append([]any(nil), ev.Messages...)
		ti.live.Store(&msgs)
		if prev != nil {
			return prev(ctx, ev)
		}
		return nil, nil
	}
}

// renderTranscript is msgs (stored history) as plain text: who said what,
// which tools ran, clipped results. Attachments are named, not included.
func renderTranscript(msgs []any) string {
	var b strings.Builder
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		if role == "system" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			if role == "tool" { // OpenAI style: a tool result is its own message
				fmt.Fprintf(&b, "[tool result] %s\n", clip(c, advisorToolOut))
			} else if strings.TrimSpace(c) != "" {
				fmt.Fprintf(&b, "[%s] %s\n", role, c)
			}
		case []any:
			for _, blk := range c {
				bm, _ := blk.(map[string]any)
				switch bm["type"] {
				case "text":
					if s, _ := bm["text"].(string); strings.TrimSpace(s) != "" {
						fmt.Fprintf(&b, "[%s] %s\n", role, s)
					}
				case "tool_use":
					fmt.Fprintf(&b, "[%s calls %v] %s\n", role, bm["name"], clip(jsonText(bm["input"]), advisorToolOut))
				case "tool_result":
					fmt.Fprintf(&b, "[tool result] %s\n", clip(toolResultText(bm["content"]), advisorToolOut))
				default:
					if ty, _ := bm["type"].(string); binaryTypes[ty] {
						fmt.Fprintf(&b, "[%s attached %s]\n", role, ty)
					}
				}
			}
		}
		calls, _ := m["tool_calls"].([]any) // OpenAI style: calls ride beside the content
		for _, raw := range calls {
			cm, _ := raw.(map[string]any)
			fn, _ := cm["function"].(map[string]any)
			args, _ := fn["arguments"].(string)
			fmt.Fprintf(&b, "[%s calls %v] %s\n", role, fn["name"], clip(args, advisorToolOut))
		}
	}
	return b.String()
}

func toolResultText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, blk := range c {
			if bm, _ := blk.(map[string]any); bm["type"] == "text" {
				s, _ := bm["text"].(string)
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
