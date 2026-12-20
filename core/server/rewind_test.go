package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// userPrompts counts the real user prompts (not tool results) in a history.
func userPrompts(hist []any) int {
	n := 0
	for _, m := range hist {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "user" && !isToolResultMsg(mm) {
			n++
		}
	}
	return n
}

// Rewind drops the last n user prompts and everything after them, so a session
// whose history is poisoned can go back to a good point without a new build.
func TestRewindDropsLastPromptsAndTheSessionContinues(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 200000})
	for i := 1; i <= 3; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("question %d", i))
	}
	before, _ := st.Get("s1")
	if got := userPrompts(before); got != 3 {
		t.Fatalf("setup: %d prompts, want 3", got)
	}

	res, err := e.Rewind("s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Prompt != "question 3" {
		t.Errorf("prompt = %q, want the dropped one so the user can edit and resend it", res.Prompt)
	}
	after, _ := st.Get("s1")
	if got := userPrompts(after); got != 2 {
		t.Fatalf("after rewind %d prompts, want 2", got)
	}
	if res.Removed != len(before)-len(after) || res.Removed == 0 {
		t.Errorf("removed = %d, want %d", res.Removed, len(before)-len(after))
	}

	// The session carries on from the earlier point; the dropped prompt is gone.
	n := len(rec.get())
	runTurn(t, e, "s1", "question 4")
	for _, b := range rec.get()[n:] {
		if b["stream"] == true && strings.Contains(js(b["messages"]), "question 3") {
			t.Fatal("the rewound prompt was sent again")
		}
	}
}

func TestRewindRefusesMoreThanThereIs(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 200000})
	runTurn(t, e, "s1", "only one")
	for _, n := range []int{0, -1, 2} {
		if _, err := e.Rewind("s1", n); err == nil {
			t.Errorf("Rewind(%d) = nil error, want one", n)
		}
	}
	if h, _ := st.Get("s1"); userPrompts(h) != 1 {
		t.Fatal("a refused rewind changed the history")
	}
}

// The case that started this: a session whose saved history carries the bad
// compaction summary can be rewound and then works.
func TestRewindPastAPoisonedSummary(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 200000})
	poisoned := []any{
		map[string]any{"role": "system", "content": "[Summary of earlier conversation]\nold work"},
		map[string]any{"role": "user", "content": "good question"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "good answer"}}},
		map[string]any{"role": "user", "content": "the prompt that broke it"},
	}
	if err := st.Save("s1", poisoned); err != nil {
		t.Fatal(err)
	}
	res, err := e.Rewind("s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Prompt != "the prompt that broke it" {
		t.Errorf("prompt = %q", res.Prompt)
	}
	runTurn(t, e, "s1", "carry on")
}

// A freehand session's saved history carries the harness's "[meter] ..."
// line as a user message; rewind goes back to the prompt the user typed.
func TestRewindSkipsTheFreehandMeterLine(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 200000})
	hist := []any{
		map[string]any{"role": "user", "content": "first"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "one"}}},
		map[string]any{"role": "user", "content": "back to the first"},
		map[string]any{"role": "user", "content": "[meter] context 1.2k tokens | cache hit 0% | cost n/a"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "two"}}},
	}
	if err := st.Save("s1", hist); err != nil {
		t.Fatal(err)
	}
	res, err := e.Rewind("s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Prompt != "back to the first" || res.Remaining != 2 {
		t.Fatalf("rewind = %+v, want the typed prompt and 2 messages left", res)
	}
	if _, err := e.Rewind("s1", 2); err == nil {
		t.Fatal("rewind 2 with one prompt left: want an error (the meter is not a prompt)")
	}
	md, n := exportMarkdown("s1", "m", time.Now(), hist)
	if strings.Contains(md, "[meter]") || n != 4 {
		t.Fatalf("export wrote the meter line or a wrong count (%d):\n%s", n, md)
	}
}
