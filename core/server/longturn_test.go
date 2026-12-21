package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// longTurn runs a short first turn and then one long one: rounds tool calls,
// each with a result of about 1000 tokens, on a window of 40,000. It returns
// the size of every turn request (in the provider's tokens), the summary
// calls made before each, and the compactions reported.
func longTurn(t *testing.T, style tn.ClientStyle, rounds int) (sizes, sums []int, done []Compaction, last llmCall) {
	t.Helper()
	isolate(t)
	summaries, round := 0, 0
	f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
		size := len(js(c.body)) / 4
		if isSummaryCall(c) {
			summaries++
			return llmReply{text: strings.Repeat("a summary of the work. ", 40), in: size, out: 250}
		}
		if !strings.Contains(c.messages(), "THE LONG TASK") {
			return llmReply{text: strings.Repeat("a long answer line. ", 300), in: size, out: 1500}
		}
		sizes, sums, last = append(sizes, size), append(sums, summaries), c
		if round++; round > rounds {
			return llmReply{text: "all done", in: size, out: 5}
		}
		return llmReply{tool: "bash", args: map[string]any{"command": fmt.Sprintf("printf 'result-%d '; printf 'x%%.0s' $(seq 1 4000)", round)}, in: size, out: 60}
	})
	p := f.provider()
	p.ContextWindow, p.CompactFraction = 40_000, 0.5
	e, _, _ := newEngine(t, p)
	runTurn(t, e, "s1", "a small question")
	ch, err := e.Stream(t.Context(), "s1", "THE LONG TASK", TurnHooks{Mode: ModeBypass, OnCompact: func(c Compaction) { done = append(done, c) }})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == "error" {
			t.Fatal(ev.Err)
		}
	}
	if len(sizes) != rounds+1 {
		t.Fatalf("the turn made %d model calls, want %d", len(sizes), rounds+1)
	}
	return sizes, sums, done, last
}

// One long turn after a short one: a compaction frees a useful share, or is
// not made, and does not run again on the next call.
func TestCompactionInALongTurnFreesAUsefulShare(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			sizes, sums, done, last := longTurn(t, style, 45)
			t.Logf("request sizes %v, summary calls so far %v, compactions %d", sizes, sums, len(done))
			if len(done) == 0 {
				t.Fatal("no compaction; the test proves nothing")
			}
			for i := 1; i < len(sizes); i++ {
				if paid := sums[i] - sums[i-1]; paid > 0 && sizes[i] > sizes[i-1]*9/10 {
					t.Errorf("request %d: %d summary call(s) paid, and the context went from %d to %d tokens", i, paid, sizes[i-1], sizes[i])
				}
			}
			if n := sums[len(sums)-1]; n != len(done) || n > 6 {
				t.Errorf("%d summary calls and %d compactions in one turn", n, len(done))
			}
			for _, c := range done {
				if c.TokensAfter > c.TokensBefore*9/10 {
					t.Errorf("a compaction that frees little was kept: %d -> %d", c.TokensBefore, c.TokensAfter)
				}
			}
			if top := maxOf(sizes); top > 40_000 {
				t.Errorf("a request of %d tokens is over the window", top)
			}
			// What the model works from: the request, one summary, the newest results.
			rest := last.messages()
			for _, want := range []string{"THE LONG TASK", "a summary of the work.", "result-45 "} {
				_, after, ok := strings.Cut(rest, want)
				if !ok {
					t.Fatalf("the last request lacks %q, or has it too early", want)
				}
				rest = after
			}
			if n := strings.Count(last.messages(), strings.TrimSpace(summaryHead)); n != 1 {
				t.Errorf("the last request has %d summaries", n)
			}
		})
	}
}

func maxOf(ns []int) (m int) {
	for _, n := range ns {
		m = max(m, n)
	}
	return m
}

// Where the history is cut: before a prompt while whole turns fit, else inside
// the newest turn, never between a tool call and its result.
func TestPlanFold(t *testing.T) {
	pad := strings.Repeat("x", 4000) // about 1000 tokens
	sys := map[string]any{"role": "system", "content": "sys"}
	user := func(s string) any { return map[string]any{"role": "user", "content": s} }
	say := func(s string) any { return map[string]any{"role": "assistant", "content": s} }
	call := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t", "name": "read"}}}
	res := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": pad}}}
	for _, tc := range []struct {
		name                string
		msgs                []any
		keep                int
		ok                  bool
		older, prompt, tail int // messages
	}{
		{"whole turns fit", []any{sys, user(pad), say(pad), user("b"), say(pad), user("c")}, 1500, true, 2, 0, 3},
		{"inside the newest turn", []any{sys, user(pad), say("ok"), user("b"), call, res, call, res, call, res}, 2500, true, 5, 1, 4},
		{"the only turn", []any{sys, user("a"), call, res, call, res}, 1500, true, 3, 1, 2},
		{"no system message", []any{user("a"), call, res, call, res}, 1500, true, 3, 1, 2},
		{"nothing kept after the prompt", []any{sys, user("a"), call, res}, 0, true, 3, 1, 0},
		{"one step only: what came before", []any{sys, user(pad), say("ok"), user("b"), call, res}, 600, true, 2, 0, 3},
		{"an earlier summary is no prompt", []any{user("a"), user(summaryHead + "s"), call, res, call, res}, 1500, true, 4, 1, 2},
		{"nor is it the system prompt", []any{map[string]any{"role": "system", "content": summaryHead + "s"}, user("a"), say(pad), user("b")}, 100, true, 3, 0, 1},
		{"a prompt alone", []any{sys, user(pad)}, 100, false, 0, 0, 1},
		{"empty", nil, 100, false, 0, 0, 0},
	} {
		f, ok := planFold(tc.msgs, tc.keep)
		if ok != tc.ok || len(f.older) != tc.older || len(f.prompt) != tc.prompt || len(f.tail) != tc.tail {
			t.Errorf("%s: ok %v, older %d, prompt %d, tail %d; want %v %d %d %d", tc.name, ok, len(f.older), len(f.prompt), len(f.tail), tc.ok, tc.older, tc.prompt, tc.tail)
		}
	}
}

// When a compaction could free only a little, no summary is asked for.
func TestNoSummaryCallWhenLittleCanBeFreed(t *testing.T) {
	ev := tn.BeforeLLMEvent{Messages: []any{
		map[string]any{"role": "system", "content": strings.Repeat("s", 40_000)},
		map[string]any{"role": "user", "content": "a small question"},
		map[string]any{"role": "assistant", "content": "a small answer"},
		map[string]any{"role": "user", "content": "go on"},
	}}
	called := false
	ov, done, err := foldHistory(ev, 10_000, 4_000, 1_000, func([]any) (string, error) { called = true; return "s", nil })
	if ov != nil || done != nil || !errors.Is(err, errLittleToFree) || called {
		t.Fatalf("ov %v, done %v, err %v, summary asked for: %v", ov, done, err, called)
	}
	// A summary as long as what it replaces is not used either.
	ev.Messages[1] = map[string]any{"role": "user", "content": strings.Repeat("q", 8_000)}
	if _, _, err = foldHistory(ev, 12_000, 4_000, 1_000, func([]any) (string, error) { return strings.Repeat("s", 8_000), nil }); !errors.Is(err, errLittleToFree) {
		t.Fatalf("err = %v", err)
	}
}
