package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func jsonMsgs(t *testing.T, s string) []any {
	t.Helper()
	var v []any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

const priorTurn = `[
 {"role":"user","content":"hi"},
 {"role":"assistant","content":[{"type":"text","text":"hello"}]}
]`

// The failed turn read a pasted image: a tool_result carrying a stored image part.
const imageTurn = `[
 {"role":"user","content":"hi"},
 {"role":"assistant","content":[{"type":"text","text":"hello"}]},
 {"role":"user","content":"look at /tmp/a.png"},
 {"role":"assistant","content":[{"type":"text","text":""},{"type":"tool_use","id":"t1","name":"read","input":{"path":"/tmp/a.png"}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.png (image/png)","parts":[{"type":"image","mimeType":"image/png","data":"AAAA"}]}]}
]`

func TestRepairStripsImageNamedByError(t *testing.T) {
	msgs, before := jsonMsgs(t, imageTurn), jsonMsgs(t, priorTurn)
	out, what := repairHistory(msgs, before, `{"error":{"message":"messages.4.content.0: Could not process image"}}`)
	if !strings.Contains(what, "1 attachment") {
		t.Fatalf("what = %q", what)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "AAAA") || !strings.Contains(string(b), removedNote) {
		t.Fatalf("image not replaced: %s", b)
	}
	if strings.Contains(string(b), `"text":""`) {
		t.Fatalf("empty text kept: %s", b)
	}
	if len(out) != len(msgs) {
		t.Fatalf("turn should be kept when only the image went: %d messages", len(out))
	}
	if string(mustJSON(msgs[4])) == string(mustJSON(out[4])) {
		t.Fatal("input history was modified in place or not repaired")
	}
	if !strings.Contains(string(mustJSON(jsonMsgs(t, imageTurn)[4])), "AAAA") {
		t.Fatal("sanity")
	}
}

func TestRepairStripsTurnImagesOnVagueError(t *testing.T) {
	msgs, before := jsonMsgs(t, imageTurn), jsonMsgs(t, priorTurn)
	out, what := repairHistory(msgs, before, `{"error":{"message":"invalid request"}}`)
	if !strings.Contains(what, "attachment") || strings.Contains(string(mustJSON(out)), "AAAA") {
		t.Fatalf("what=%q out=%s", what, mustJSON(out))
	}
}

func TestRepairDropsFailedTurnWhenNothingElse(t *testing.T) {
	before := jsonMsgs(t, priorTurn)
	msgs := append(jsonMsgs(t, priorTurn), map[string]any{"role": "user", "content": "bad \x00 data"})
	out, what := repairHistory(msgs, before, `{"error":{"message":"invalid request"}}`)
	if what != "removed the failed turn from this session's history" || len(out) != 2 {
		t.Fatalf("what=%q len=%d", what, len(out))
	}
}

func TestRepairLeavesHistoryAfterCompaction(t *testing.T) {
	// Compaction rewrote the history during the turn: the prefix no longer
	// matches, so the turn is not dropped by index.
	before := jsonMsgs(t, priorTurn)
	msgs := jsonMsgs(t, `[{"role":"user","content":"summary"},{"role":"user","content":"next"}]`)
	if _, what := repairHistory(msgs, before, "invalid request"); what != "" {
		t.Fatalf("what = %q", what)
	}
}

func TestRejectedSkipsOverflowAndAuth(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&tn.ProviderError{Status: 400, Body: "Could not process image"}, true},
		{fmt.Errorf("wrapped: %w", &tn.ProviderError{Status: 422, Body: "bad"}), true},
		{&tn.ProviderError{Status: 400, Body: "prompt is too long: 300000 tokens > 200000 maximum"}, false},
		{&tn.ProviderError{Status: 401, Body: "bad key"}, false},
		{&tn.ProviderError{Status: 429, Body: "slow down"}, false},
		{errors.New("network down"), false},
	}
	for _, c := range cases {
		if _, got := rejected(c.err); got != c.want {
			t.Errorf("rejected(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestRepairAfterRejectSavesAndExplains(t *testing.T) {
	store := tn.NewInMemoryConversationStore()
	store.Save("s1", jsonMsgs(t, imageTurn))
	e := &Toolnexus{store: store}
	err := e.repairAfterReject("s1", Provider{}, jsonMsgs(t, priorTurn), &tn.ProviderError{Status: 400, Body: "Could not process image"})
	if !strings.Contains(err.Error(), "Send your message again") {
		t.Fatalf("err = %v", err)
	}
	var pe *tn.ProviderError
	if !errors.As(err, &pe) {
		t.Fatal("the provider error must stay reachable")
	}
	got, _ := store.Get("s1")
	if strings.Contains(string(mustJSON(got)), "AAAA") {
		t.Fatal("image still stored")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// The first turn of a session fails: nothing came before, so the whole
// saved turn goes (nil before vs a saved list must still count as a match).
func TestRepairDropsFirstTurn(t *testing.T) {
	msgs := jsonMsgs(t, `[{"role":"system","content":"sys"},{"role":"user","content":"bad"}]`)
	out, what := repairHistory(msgs, nil, "invalid request")
	if what != "removed the failed turn from this session's history" || len(out) != 0 {
		t.Fatalf("what=%q out=%v", what, out)
	}
}
