package server

import (
	"fmt"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// anthropicPairingErrors applies the rule Anthropic enforces: consecutive
// messages of one role are merged, and the user turn after an assistant turn
// with tool_use blocks must start with a tool_result for every one of them,
// before any other block. A violation is the 400
// "tool_use ids were found without tool_result blocks immediately after".
func anthropicPairingErrors(msgs []any) []string {
	type turn struct {
		role   string
		blocks []map[string]any
	}
	var turns []turn
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		var bl []map[string]any
		switch c := mm["content"].(type) {
		case string:
			bl = []map[string]any{{"type": "text", "text": c}}
		case []any:
			for _, b := range c {
				if bm, ok := b.(map[string]any); ok {
					bl = append(bl, bm)
				}
			}
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].blocks = append(turns[n-1].blocks, bl...)
		} else {
			turns = append(turns, turn{role, bl})
		}
	}
	var errs []string
	for i, t := range turns {
		if t.role != "assistant" {
			continue
		}
		var ids []string
		for _, b := range t.blocks {
			if b["type"] == "tool_use" {
				id, _ := b["id"].(string)
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		if i+1 >= len(turns) || turns[i+1].role != "user" {
			errs = append(errs, fmt.Sprintf("turn %d: tool_use %v has no user turn after it", i, ids))
			continue
		}
		lead := map[string]bool{}
		i2 := 0
		for ; i2 < len(turns[i+1].blocks) && turns[i+1].blocks[i2]["type"] == "tool_result"; i2++ {
			id, _ := turns[i+1].blocks[i2]["tool_use_id"].(string)
			lead[id] = true
		}
		for _, id := range ids {
			if !lead[id] {
				errs = append(errs, fmt.Sprintf("turn %d: tool_use %s has no tool_result at the start of the next user turn", i, id))
			}
		}
		for _, b := range turns[i+1].blocks[i2:] {
			if b["type"] == "tool_result" {
				errs = append(errs, fmt.Sprintf("turn %d: a tool_result comes after other content", i+1))
			}
		}
	}
	return errs
}

// What a session of yours actually stored: a prompt typed while a tool was
// running landed between the tool_use and the "interrupted" tool_result.
const queuedBetween = `[
 {"role":"user","content":"look at the site"},
 {"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}]},
 {"role":"user","content":"also start looking into the logs"},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"interrupted: the turn ended before this tool returned."}]}
]`

func TestValidateHistoryQueuedPromptBeforeToolResult(t *testing.T) {
	msgs := jsonMsgs(t, queuedBetween)
	before := string(mustJSON(msgs))
	if errs := anthropicPairingErrors(msgs); len(errs) == 0 {
		t.Fatal("test shape is not the poisoned one")
	}
	out, notes := validateHistory(tn.StyleAnthropic, msgs)
	if out == nil {
		t.Fatal("poisoned history passed the guard unchanged")
	}
	if errs := anthropicPairingErrors(out); len(errs) != 0 {
		t.Fatalf("still rejected by the pairing rule: %v\n%s", errs, mustJSON(out))
	}
	b := string(mustJSON(out))
	if !strings.Contains(b, "also start looking into the logs") {
		t.Fatalf("the queued prompt was lost: %s", b)
	}
	if len(notes) == 0 {
		t.Fatal("no note about the repair")
	}
	if string(mustJSON(msgs)) != before {
		t.Fatal("input was modified")
	}
}

// Parallel tool calls are stored as consecutive assistant messages; that is
// valid (the API merges them) and must not be touched.
func TestValidateHistoryLeavesParallelToolCallsAlone(t *testing.T) {
	msgs := jsonMsgs(t, `[
 {"role":"user","content":"go"},
 {"role":"assistant","content":[{"type":"tool_use","id":"a","name":"glob","input":{}}]},
 {"role":"assistant","content":[{"type":"tool_use","id":"b","name":"glob","input":{}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"x"},{"type":"tool_result","tool_use_id":"b","content":"y"}]},
 {"role":"assistant","content":[{"type":"text","text":"done"}]}
]`)
	if errs := anthropicPairingErrors(msgs); len(errs) != 0 {
		t.Fatalf("test shape should be valid: %v", errs)
	}
	if out, notes := validateHistory(tn.StyleAnthropic, msgs); out != nil {
		t.Fatalf("valid history changed: %s %v", mustJSON(out), notes)
	}
}

// A result that is not in the user turn right after its call cannot be fixed
// by reordering: the pair is left out, the text around it is kept.
func TestValidateHistoryDropsAPairThatIsNotAdjacent(t *testing.T) {
	msgs := jsonMsgs(t, `[
 {"role":"user","content":"go"},
 {"role":"assistant","content":[{"type":"text","text":"calling"},{"type":"tool_use","id":"far","name":"bash","input":{}}]},
 {"role":"user","content":"typed meanwhile"},
 {"role":"assistant","content":[{"type":"text","text":"reply"}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"far","content":"late"}]}
]`)
	out, _ := validateHistory(tn.StyleAnthropic, msgs)
	if out == nil {
		t.Fatal("unchanged")
	}
	if errs := anthropicPairingErrors(out); len(errs) != 0 {
		t.Fatalf("still rejected: %v\n%s", errs, mustJSON(out))
	}
	b := string(mustJSON(out))
	if !strings.Contains(b, "calling") || !strings.Contains(b, "typed meanwhile") || !strings.Contains(b, "reply") {
		t.Fatalf("text lost: %s", b)
	}
}

// On a real turn: the poisoned history from the session above never reaches
// the provider in a shape it rejects.
func TestTurnNeverSendsToolResultAfterQueuedText(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		return map[string]any{"input_tokens": 50, "output_tokens": 1}
	})
	p := Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: 100000, CompactFraction: 1}
	e, _, _ := newEngine(t, p)
	if err := e.store.Save("s1", jsonMsgs(t, queuedBetween)); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "carry on")
	n := 0
	for i, b := range rec.get() {
		if b["stream"] != true {
			continue
		}
		n++
		msgs, _ := b["messages"].([]any)
		if errs := anthropicPairingErrors(msgs); len(errs) != 0 {
			t.Fatalf("request %d would be rejected: %v\n%s", i, errs, js(b["messages"]))
		}
	}
	if n == 0 {
		t.Fatal("no request made")
	}
}
