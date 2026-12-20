// Package huddleroom runs a huddle room inside Karya (ADR 1).
//
// huddle's room package owns the rules (speaking order, rounds, depth, the
// owner-weighted vote, the verdict). This package owns the loop: it asks a
// Speaker for each persona's turn and vote, feeds the answers into the room,
// and reports progress through an emit callback. It never calls a model
// itself; the Speaker does (a Karya subagent in production, a fake in tests).
package huddleroom

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/muthuishere/huddle-next/personas"
	"github.com/muthuishere/huddle-next/room"
)

// TurnRequest is what a persona is asked in one round.
type TurnRequest struct {
	Question string
	Persona  string
	Brief    string // persona style card, used as the subagent's system prompt
	Round    int
	MinWhys  int // the answer must reach at least this many whys
	Trail    []room.RoundTrail
}

// TurnReply is one persona's answer for one round.
type TurnReply struct {
	Stance string
	Whys   []string
}

// VoteRequest asks a persona for its final position.
type VoteRequest struct {
	Question string
	Persona  string
	Brief    string
	Trail    []room.RoundTrail
}

// VoteReply is one persona's final vote.
type VoteReply struct {
	Position   string
	Confidence float64
	Reason     string
}

// Speaker produces persona answers. Karya implements it with subagents.
type Speaker interface {
	Turn(ctx context.Context, req TurnRequest) (TurnReply, error)
	Vote(ctx context.Context, req VoteRequest) (VoteReply, error)
}

// Event reports progress; exactly one of Turn, Vote, Verdict is set.
type Event struct {
	Turn    *room.Turn
	Vote    *room.Vote
	Verdict *room.Verdict
}

// Options configure one room.
type Options struct {
	ID       string
	Question string
	Owner    string   // the deciding persona, e.g. "arasan"
	Personas []string // includes Owner
	Rounds   int      // 0 means room.MinRounds
	Roster   *personas.Roster
	Now      func() time.Time
}

// Run drives the room to a verdict. The verdict's Decision is the resolved
// vote; escalated verdicts are returned, not hidden.
func Run(ctx context.Context, sp Speaker, o Options, emit func(Event)) (room.Verdict, error) {
	if sp == nil {
		return room.Verdict{}, errors.New("huddleroom: nil Speaker")
	}
	if o.Roster == nil {
		return room.Verdict{}, errors.New("huddleroom: nil Roster")
	}
	if emit == nil {
		emit = func(Event) {}
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	rounds := o.Rounds
	if rounds == 0 {
		rounds = room.MinRounds
	}
	s, err := room.New(room.Options{ID: o.ID, Question: o.Question, Owner: o.Owner,
		Personas: o.Personas, Rounds: rounds, Now: now()})
	if err != nil {
		return room.Verdict{}, err
	}
	briefs := make(map[string]string, len(s.Personas))
	for _, id := range s.Personas {
		p, ok := o.Roster.Get(id)
		if !ok {
			return room.Verdict{}, fmt.Errorf("huddleroom: unknown persona %q", id)
		}
		card, err := personas.Style(p, "")
		if err != nil {
			return room.Verdict{}, fmt.Errorf("huddleroom: style %s: %w", id, err)
		}
		briefs[id] = card.Markdown()
	}

	depth := map[string]int{}
	for round := 1; round <= s.Rounds; round++ {
		for _, id := range s.SpeakingOrder {
			if err := ctx.Err(); err != nil {
				return room.Verdict{}, err
			}
			min := room.MinWhys
			if depth[id] > min {
				min = depth[id]
			}
			r, err := sp.Turn(ctx, TurnRequest{Question: s.Question, Persona: id, Brief: briefs[id],
				Round: round, MinWhys: min, Trail: s.Trail()})
			if err != nil {
				return room.Verdict{}, fmt.Errorf("huddleroom: %s round %d: %w", id, round, err)
			}
			t, err := s.RecordTurn(round, id, r.Stance, r.Whys)
			if err != nil {
				return room.Verdict{}, fmt.Errorf("huddleroom: %s round %d rejected: %w", id, round, err)
			}
			depth[id] = t.Depth
			emit(Event{Turn: &t})
		}
	}
	for _, id := range s.SpeakingOrder {
		if err := ctx.Err(); err != nil {
			return room.Verdict{}, err
		}
		r, err := sp.Vote(ctx, VoteRequest{Question: s.Question, Persona: id, Brief: briefs[id], Trail: s.Trail()})
		if err != nil {
			return room.Verdict{}, fmt.Errorf("huddleroom: %s vote: %w", id, err)
		}
		v, err := s.RecordVote(id, r.Position, r.Confidence, r.Reason)
		if err != nil {
			return room.Verdict{}, fmt.Errorf("huddleroom: %s vote rejected: %w", id, err)
		}
		emit(Event{Vote: &v})
	}
	v, err := room.BuildVerdict(s, "", "", nil, now())
	if err != nil {
		return room.Verdict{}, err
	}
	emit(Event{Verdict: &v})
	return v, nil
}
