package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

var bothStyles = []tn.ClientStyle{tn.StyleAnthropic, tn.StyleOpenAI}

func isSummaryCall(c llmCall) bool {
	return strings.HasPrefix(c.system, summarizerPrompt) || strings.HasPrefix(c.system, handoverPrompt)
}

// summaryServer answers turns with a long text and summary calls with sum.
func summaryServer(t *testing.T, style tn.ClientStyle, sum llmReply) (*scriptedLLM, func() []llmCall) {
	f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
		if isSummaryCall(c) {
			return sum
		}
		return llmReply{text: strings.Repeat("a long answer line. ", 60), in: 100, out: 50}
	})
	return f, func() []llmCall {
		var out []llmCall
		for _, c := range f.got() {
			if isSummaryCall(c) {
				out = append(out, c)
			}
		}
		return out
	}
}

// A summary call asks for as much output as a turn on the same model does,
// not the toolnexus default of 4096, and without the turn's thinking, which
// would take its tokens from the summary.
func TestSummaryCallUsesTheModelsOutputLimit(t *testing.T) {
	isolate(t)
	f, summaries := summaryServer(t, tn.StyleAnthropic, llmReply{text: "short summary", in: 10, out: 5})
	p := f.provider()
	p.MaxOutput, p.Thinking = 32000, "high"
	p.Params = map[string]any{"service_tier": "standard_only"}
	e, _, _ := newEngine(t, p)
	runTurn(t, e, "s1", "question one")
	runTurn(t, e, "s1", "question two")
	if _, err := e.Compact(context.Background(), "s1", ""); err != nil {
		t.Fatal(err)
	}
	got := summaries()
	if len(got) != 1 {
		t.Fatalf("%d summary calls, want 1", len(got))
	}
	b := got[0].body
	if b["max_tokens"] != float64(32000) {
		t.Errorf("summary max_tokens = %v, want the model's 32000", b["max_tokens"])
	}
	if b["thinking"] != nil {
		t.Errorf("summary call thinks: %v", b["thinking"])
	}
	if b["service_tier"] != "standard_only" {
		t.Errorf("the provider's own params are missing: %v", js(b["service_tier"]))
	}
}

// A summary cut off at the output limit has lost its end (what remains to be
// done). It must not replace the history, nor become the handover note.
func TestCutOffSummaryIsNotSaved(t *testing.T) {
	for _, style := range bothStyles {
		for _, tc := range []struct {
			name string
			sum  llmReply
			want string
		}{
			{"cut off", llmReply{text: "## Goal\nship the thing, then the most important st", cut: true, in: 10, out: 4096}, "cut off"},
			{"empty", llmReply{text: " ", in: 10, out: 0}, "empty"},
		} {
			t.Run(string(style)+"/"+tc.name, func(t *testing.T) {
				isolate(t)
				f, _ := summaryServer(t, style, tc.sum)
				e, root, st := newEngine(t, f.provider())
				runTurn(t, e, "s1", "question one")
				runTurn(t, e, "s1", "question two")
				before, _ := st.Get("s1")

				if _, err := e.Compact(context.Background(), "s1", ""); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("compact error = %v, want one that says the summary was %s", err, tc.want)
				}
				if after, _ := st.Get("s1"); js(after) != js(before) {
					t.Errorf("the history was replaced: %s", js(after))
				}

				if err := os.MkdirAll(filepath.Join(root, ".karya"), 0o700); err != nil {
					t.Fatal(err)
				}
				old := "the note from last time"
				if err := os.WriteFile(HandoverPath(root), []byte(old), 0o600); err != nil {
					t.Fatal(err)
				}
				s := New("tok", nil)
				s.SetEngine(e, nil)
				if _, err := queryHandover(s, context.Background(), "s1", ""); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("handover error = %v, want one that says the note was %s", err, tc.want)
				}
				if b, _ := os.ReadFile(HandoverPath(root)); string(b) != old {
					t.Errorf("the handover note was replaced: %s", b)
				}
			})
		}
	}
}

// In a turn, a cut-off summary leaves the full context, and the next model
// call of the same turn does not pay for another one straight away.
func TestCutOffSummaryInATurnKeepsContextAndWaits(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			isolate(t)
			round, summaries := 0, 0
			f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
				if isSummaryCall(c) {
					summaries++
					return llmReply{text: "half a summ", cut: true, in: 10, out: 4096}
				}
				if strings.Contains(c.messages(), "question two") {
					if round++; round <= 6 {
						return llmReply{tool: "glob", args: map[string]any{"pattern": "*.none"}, in: 9000 + 10*round, out: 5}
					}
					return llmReply{text: "all done", in: 9100, out: 5}
				}
				return llmReply{text: strings.Repeat("a long answer line. ", 400), in: 9000, out: 2000}
			})
			p := f.provider()
			p.ContextWindow, p.CompactFraction = 10_000, 0.5
			e, _, st := newEngine(t, p)
			runTurn(t, e, "s1", "question one")
			var frames int
			ch, err := e.Stream(context.Background(), "s1", "question two", TurnHooks{Mode: ModeBypass, OnCompact: func(Compaction) { frames++ }})
			if err != nil {
				t.Fatal(err)
			}
			for ev := range ch {
				if ev.Type == "error" {
					t.Fatal(ev.Err)
				}
			}
			if round != 7 {
				t.Fatalf("the turn made %d model calls, want 7; the test proves nothing", round)
			}
			if summaries != 1 {
				t.Errorf("%d summary calls in one turn, want 1", summaries)
			}
			if frames != 0 {
				t.Errorf("%d compactions reported although none was made", frames)
			}
			if h, _ := st.Get("s1"); !strings.Contains(js(h), "question one") || strings.Contains(js(h), "half a summ") {
				t.Errorf("history lost its start or kept the cut-off summary: %s", js(h))
			}
		})
	}
}

// The prompts bound the length, so a summary ends by itself.
func TestSummaryPromptsAskForABoundedLength(t *testing.T) {
	for name, p := range map[string]string{"compaction": summarizerPrompt, "handover": handoverPrompt} {
		if !strings.Contains(p, "words") {
			t.Errorf("the %s prompt sets no length: %s", name, p)
		}
	}
}
