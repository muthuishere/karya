package server

import (
	"encoding/json"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

const cleanTool = `[
 {"role":"user","content":"list files"},
 {"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"t1","name":"glob","input":{}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.go"}]},
 {"role":"assistant","content":[{"type":"text","text":"done"}]},
 {"role":"user","content":"thanks"}
]`

func TestValidateHistoryLeavesCleanHistoryAlone(t *testing.T) {
	for _, style := range []tn.ClientStyle{tn.StyleAnthropic, tn.StyleOpenAI} {
		out, notes := validateHistory(style, jsonMsgs(t, cleanTool))
		if out != nil || len(notes) != 0 {
			t.Fatalf("%v: clean history changed: %s %v", style, mustJSON(out), notes)
		}
	}
}

func TestValidateHistoryDropsOrphanToolResult(t *testing.T) {
	msgs := jsonMsgs(t, `[
 {"role":"user","content":"hi"},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","content":"x"},{"type":"text","text":"keep me"}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"gone2","content":"y"}]},
 {"role":"user","content":"next"}
]`)
	out, notes := validateHistory(tn.StyleAnthropic, msgs)
	b := string(mustJSON(out))
	if strings.Contains(b, "tool_result") || !strings.Contains(b, "keep me") || len(out) != 3 {
		t.Fatalf("orphan results not removed: %s", b)
	}
	if len(notes) == 0 {
		t.Fatal("no note about the repair")
	}
	if !strings.Contains(string(mustJSON(msgs)), "gone2") {
		t.Fatal("input was modified")
	}
}

func TestValidateHistoryDropsOrphanToolUse(t *testing.T) {
	msgs := jsonMsgs(t, `[
 {"role":"user","content":"hi"},
 {"role":"assistant","content":[{"type":"text","text":"calling"},{"type":"tool_use","id":"lost","name":"glob","input":{}}]},
 {"role":"user","content":"next"}
]`)
	out, _ := validateHistory(tn.StyleAnthropic, msgs)
	b := string(mustJSON(out))
	if strings.Contains(b, "tool_use") || !strings.Contains(b, "calling") {
		t.Fatalf("orphan tool_use not removed: %s", b)
	}
}

func TestValidateHistoryFirstMessageIsUserOnAnthropic(t *testing.T) {
	msgs := jsonMsgs(t, `[
 {"role":"assistant","content":[{"type":"text","text":"stray"}]},
 {"role":"user","content":"hi"}
]`)
	out, notes := validateHistory(tn.StyleAnthropic, msgs)
	if len(out) != 1 || out[0].(map[string]any)["role"] != "user" || len(notes) == 0 {
		t.Fatalf("leading assistant kept: %s %v", mustJSON(out), notes)
	}
	if out, _ := validateHistory(tn.StyleOpenAI, msgs); out != nil {
		t.Fatalf("openai style must be untouched: %s", mustJSON(out))
	}
}

func TestExplainRejectedHistoryNamesRewind(t *testing.T) {
	msgs := jsonMsgs(t, `[{"role":"user","content":"a"},{"role":"assistant","content":"short reply"},{"role":"user","content":"`+strings.Repeat("x", 200)+`"}]`)
	got := explainRejectedHistory(msgs, `{"error":{"message":"messages.2: bad thing"}}`)
	if !strings.Contains(got, "message 2") || !strings.Contains(got, "/rewind") || !strings.Contains(got, "user") || strings.Contains(got, strings.Repeat("x", 100)) {
		t.Fatalf("got %q", got)
	}
	if explainRejectedHistory(msgs, `{"error":{"message":"nothing indexed"}}`) != "" {
		t.Fatal("no index, no explanation")
	}
	if explainRejectedHistory(msgs, `messages.9: out of range`) != "" {
		t.Fatal("index past the history must give nothing")
	}
	_ = json.Marshal
}

// A 400 that names a message the repair cannot fix ends in one plain line that
// names /rewind, not a silent loop of the same failure.
func TestRepairAfterRejectNamesRewindWhenUnfixable(t *testing.T) {
	store := tn.NewInMemoryConversationStore()
	store.Save("s1", jsonMsgs(t, priorTurn))
	e := &Toolnexus{store: store}
	err := e.repairAfterReject("s1", Provider{}, jsonMsgs(t, priorTurn), &tn.ProviderError{Status: 400, Body: `{"error":{"message":"messages.1: unexpected thing"}}`})
	if err == nil || !strings.Contains(err.Error(), "message 1") || !strings.Contains(err.Error(), "/rewind") {
		t.Fatalf("err = %v", err)
	}
}

// The guard runs on a real turn: a stored orphan tool_result never reaches the provider.
func TestTurnNeverSendsOrphanToolResult(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	p := Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 100000, CompactFraction: 1}
	e, _, _ := newEngine(t, p)
	e.store.Save("s1", jsonMsgs(t, `[
 {"role":"user","content":"hi"},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","content":"x"}]}
]`))
	runTurn(t, e, "s1", "next")
	for i, b := range rec.get() {
		if strings.Contains(js(b["messages"]), "tool_result") {
			t.Fatalf("request %d carries the orphan tool_result: %s", i, js(b["messages"]))
		}
	}
	if len(rec.get()) == 0 {
		t.Fatal("no request made")
	}
}

// A provider that reuses a tool id across turns is not a poisoned history.
func TestValidateHistoryKeepsReusedToolIDs(t *testing.T) {
	msgs := jsonMsgs(t, cleanTool)
	msgs = append(msgs, jsonMsgs(t, cleanTool)...)
	if out, notes := validateHistory(tn.StyleAnthropic, msgs); out != nil {
		t.Fatalf("changed: %s %v", mustJSON(out), notes)
	}
}
