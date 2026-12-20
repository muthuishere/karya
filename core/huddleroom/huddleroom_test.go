package huddleroom

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/huddle-next/personas"
	"github.com/muthuishere/huddle-next/room"
)

// fakeSpeaker stands in for subagents: no model, no network.
type fakeSpeaker struct {
	positions map[string]string
	turns     []TurnRequest
	failOn    string
}

func (f *fakeSpeaker) Turn(_ context.Context, r TurnRequest) (TurnReply, error) {
	if r.Persona == f.failOn {
		return TurnReply{}, errors.New("provider down")
	}
	f.turns = append(f.turns, r)
	whys := make([]string, r.MinWhys)
	for i := range whys {
		whys[i] = fmt.Sprintf("%s why %d", r.Persona, i+1)
	}
	return TurnReply{Stance: f.positions[r.Persona], Whys: whys}, nil
}

func (f *fakeSpeaker) Vote(_ context.Context, r VoteRequest) (VoteReply, error) {
	return VoteReply{Position: f.positions[r.Persona], Confidence: 0.8, Reason: "because"}, nil
}

func roster(t *testing.T) *personas.Roster {
	t.Helper()
	r, err := personas.Resolve([]personas.Source{personas.BuiltinSource()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func opts(t *testing.T) Options {
	return Options{ID: "r1", Question: "Queue messages in core or term?", Owner: "arasan",
		Personas: []string{"arasan", "shaama", "suren"}, Roster: roster(t),
		Now: func() time.Time { return time.Date(2026, 11, 1, 22, 0, 0, 0, time.UTC) }}
}

func TestRunReachesVerdictAndEmitsInOrder(t *testing.T) {
	sp := &fakeSpeaker{positions: map[string]string{"arasan": "core", "shaama": "core", "suren": "term"}}
	var turns, votes, verdicts int
	v, err := Run(context.Background(), sp, opts(t), func(e Event) {
		switch {
		case e.Turn != nil:
			if votes > 0 {
				t.Fatal("turn after vote")
			}
			turns++
		case e.Vote != nil:
			votes++
		case e.Verdict != nil:
			verdicts++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if turns != 3*room.MinRounds || votes != 3 || verdicts != 1 {
		t.Fatalf("turns=%d votes=%d verdicts=%d", turns, votes, verdicts)
	}
	if v.Decision != "core" || v.Tally.Resolved != "core" {
		t.Fatalf("decision=%q", v.Decision)
	}
	if sp.turns[len(sp.turns)-1].Persona != "arasan" {
		t.Fatal("owner must speak last")
	}
	if !strings.Contains(sp.turns[0].Brief, "#") && sp.turns[0].Brief == "" {
		t.Fatal("persona brief missing")
	}
}

func TestRunStopsOnSpeakerError(t *testing.T) {
	sp := &fakeSpeaker{positions: map[string]string{}, failOn: "shaama"}
	if _, err := Run(context.Background(), sp, opts(t), nil); err == nil || !strings.Contains(err.Error(), "provider down") {
		t.Fatalf("err=%v", err)
	}
}

func TestRunRejectsUnknownPersona(t *testing.T) {
	o := opts(t)
	o.Personas = []string{"arasan", "nobody-here"}
	if _, err := Run(context.Background(), &fakeSpeaker{}, o, nil); err == nil {
		t.Fatal("want error")
	}
}

func TestRunHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, &fakeSpeaker{}, opts(t), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}
