package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// personaLLM answers turns with a 3-why stance and votes with "ship it".
func personaLLM(t *testing.T, calls *atomic.Int32) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		reply := `{"position":"ship it","confidence":0.8,"reason":"tested"}`
		if strings.Contains(string(raw), "Round ") {
			reply = "Here: {\"stance\":\"ship it\",\"whys\":[\"users wait\",\"because no release\",\"because fear of bugs\"]}"
		}
		b, _ := json.Marshal(reply)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\ndata: [DONE]\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestHuddleToolDecides(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("HOME", t.TempDir()) // only builtin personas
	var calls atomic.Int32
	llm := personaLLM(t, &calls)
	e := &Toolnexus{root: t.TempDir(), provider: Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}}
	res, err := e.huddleTool().Execute(map[string]any{"question": "Should we ship the single karya binary today?", "personas": []any{"maya"}}, nil)
	if err != nil || res.IsError {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Output, "Decision: ship it") || !strings.Contains(res.Output, "arasan") || !strings.Contains(res.Output, "maya") {
		t.Fatalf("verdict: %s", res.Output)
	}
	if n := calls.Load(); n != 2*3+2 { // 2 personas x 3 rounds + 2 votes
		t.Fatalf("LLM calls = %d", n)
	}
}
