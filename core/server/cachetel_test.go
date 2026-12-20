package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/wire"
)

// usageFake is an Anthropic Messages stub whose usage for request n comes
// from usage(n): {input, cache_read, cache_write}. message_delta repeats the
// input counts (cumulative, as the API may) to prove they are not added twice.
func usageFake(t *testing.T, rec *recorder, usage func(n int) [3]int) *httptest.Server {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec.add(raw)
		mu.Lock()
		n++
		u := usage(n)
		mu.Unlock()
		us := map[string]any{"input_tokens": u[0], "cache_read_input_tokens": u[1], "cache_creation_input_tokens": u[2], "output_tokens": 0}
		ev := func(v any) { fmt.Fprintf(w, "event: x\ndata: %s\n\n", js(v)) }
		w.Header().Set("Content-Type", "text/event-stream")
		ev(map[string]any{"type": "message_start", "message": map[string]any{"usage": us}})
		ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}})
		ev(map[string]any{"type": "content_block_stop", "index": 0})
		us2 := map[string]any{"input_tokens": u[0], "cache_read_input_tokens": u[1], "cache_creation_input_tokens": u[2], "output_tokens": 7}
		ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": us2})
		ev(map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A healthy session: request 1 writes the prefix, later ones read it.
// Per-request numbers are recorded (not the per-turn total), the ratio is
// computed over input + cache, and nothing is flagged.
func TestCacheTelemetryRecordsPerRequest(t *testing.T) {
	rec := &recorder{}
	srv := usageFake(t, rec, func(n int) [3]int {
		if n == 1 {
			return [3]int{100, 0, 9000}
		}
		return [3]int{100, 9000, 50}
	})
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"})
	for i := 0; i < 5; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("prompt %d", i))
	}
	st := e.CacheStats("s1")
	if st == nil || st.Turns != 5 || st.Main.Requests != 5 {
		t.Fatalf("stats = %+v", st)
	}
	r1, r2 := st.Recent[0], st.Recent[1]
	if r1.Prompt != 9100 || r1.CacheWrite != 9000 || r1.CacheRead != 0 || r1.Output != 7 {
		t.Errorf("request 1 = %+v", r1)
	}
	if r2.Prompt != 9150 || r2.CacheRead != 9000 || r2.Turn != 2 || r2.Anomaly != "" {
		t.Errorf("request 2 = %+v", r2)
	}
	if st.Main.WarmRatio < 0.9 || len(st.Warnings) != 0 {
		t.Errorf("warm ratio %.2f, warnings %v", st.Main.WarmRatio, st.Warnings)
	}
	if st.Plan == nil || st.Plan.Adapter != adapterAnthropic {
		t.Errorf("plan = %+v", st.Plan)
	}
	out := renderCacheStats(st)
	for _, want := range []string{"anthropic plan", "main: 5 requests", "turn 5 main#5"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

// The anomalies: a request that should have hit the unchanged prefix but
// read 0 (prefix_miss), and, after turn 3, a main loop under 50% cached
// (low_ratio, warned once).
func TestCacheTelemetryAnomalies(t *testing.T) {
	rec := &recorder{}
	srv := usageFake(t, rec, func(n int) [3]int {
		if n == 1 {
			return [3]int{100, 0, 9000}
		}
		return [3]int{100, 0, 9000} // every request writes again: the cache never hits
	})
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"})
	for i := 0; i < 5; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("prompt %d", i))
	}
	st := e.CacheStats("s1")
	if st.Recent[0].Anomaly != "" || st.Recent[1].Anomaly != "prefix_miss" {
		t.Errorf("anomalies: %q %q", st.Recent[0].Anomaly, st.Recent[1].Anomaly)
	}
	var miss, low int
	for _, w := range st.Warnings {
		switch {
		case strings.Contains(w, "read 0 of"):
			miss++
		case strings.Contains(w, "cache is not hitting"):
			low++
		}
	}
	if miss != 4 || low != 1 {
		t.Errorf("warnings: %d prefix misses, %d low-ratio (want 4, 1): %v", miss, low, st.Warnings)
	}
}

// Below the provider's minimum cacheable size, or on a provider that does
// not report cache use, a zero read is not an anomaly.
func TestCacheTelemetryNoFalseAlarms(t *testing.T) {
	rec := &recorder{}
	srv := usageFake(t, rec, func(n int) [3]int {
		if n == 1 {
			return [3]int{100, 0, 900}
		}
		return [3]int{1000, 0, 0}
	})
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"})
	for i := 0; i < 5; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("prompt %d", i))
	}
	if st := e.CacheStats("s1"); len(st.Warnings) != 0 {
		t.Errorf("warnings on a small prompt: %v", st.Warnings)
	}

	var ct cacheTelemetry
	cs := ct.newStream("x", roleChild, "m", openAIKeyAdapter{reports: false}, nil)
	cs.record(map[string]any{"prompt_tokens": 50000.0, "prompt_tokens_details": map[string]any{"cached_tokens": 40000.0}})
	cs.record(map[string]any{"prompt_tokens": 50000.0})
	if st := ct.Stats("x"); len(st.Warnings) != 0 || st.Recent[1].Anomaly != "" {
		t.Errorf("anomaly on a provider that does not report: %+v", st)
	}
}

// A changed prefix is churn, not a miss; it is named on the record.
func TestCacheTelemetryChurn(t *testing.T) {
	var ct cacheTelemetry
	cs := ct.newStream("x", roleChild, "m", anthropicAdapter{reports: true}, childPlan(anthropicAdapter{}))
	cs.observe(map[string]any{"tools": []any{"a"}, "system": "s"})
	cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9000.0})
	cs.observe(map[string]any{"tools": []any{"a", "b"}, "system": "s"})
	cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9100.0})
	r := ct.Stats("x").Recent[1]
	if r.Anomaly != "" || len(r.Churn) != 1 || r.Churn[0] != "tools" {
		t.Errorf("record = %+v", r)
	}
}

// Usage parsing: OpenAI-style cached_tokens and OpenRouter's
// cache_write_tokens, DeepSeek's hit count, Anthropic's split input.
func TestUsageRecordShapes(t *testing.T) {
	for _, c := range []struct {
		u                    map[string]any
		prompt, read, writes int64
	}{
		{map[string]any{"prompt_tokens": 100.0, "completion_tokens": 5.0, "prompt_tokens_details": map[string]any{"cached_tokens": 80.0, "cache_write_tokens": 10.0}}, 100, 80, 10},
		{map[string]any{"prompt_tokens": 100.0, "prompt_cache_hit_tokens": 64.0}, 100, 64, 0},
		{map[string]any{"input_tokens": 10.0, "cache_read_input_tokens": 80.0, "cache_creation_input_tokens": 10.0}, 100, 80, 10},
	} {
		r := usageRecord(c.u)
		if r == nil || r.Prompt != c.prompt || r.CacheRead != c.read || r.CacheWrite != c.writes {
			t.Errorf("%v -> %+v", c.u, r)
		}
	}
	if usageRecord(map[string]any{}) != nil {
		t.Error("empty usage recorded")
	}
}

// OpenAI-style streaming: the usage chunk at the end is read off the wire
// and the session key reaches the request (main loop through the adapter).
func TestCacheTelemetryOpenAIStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3000,\"completion_tokens\":2,\"prompt_tokens_details\":{\"cached_tokens\":2048}}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "gpt-test", KeyValue: "fake-key"})
	runTurn(t, e, "s1", "hello")
	st := e.CacheStats("s1")
	if st == nil || st.Main.Requests != 1 || st.Main.CacheRead != 2048 || st.Main.Prompt != 3000 || st.Plan.Adapter != adapterOpenAIKey {
		t.Fatalf("stats = %+v", st)
	}
}

// Snapshot/replay: after a server restart a resumed session sends the same
// tools and system bytes (marks included) as before, under the same plan,
// even though a new session in the folder would now render differently.
func TestCachePrefixReplayAcrossRestart(t *testing.T) {
	rec := &recorder{}
	srv := anthropicFake(t, rec)
	p := Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"}
	root := t.TempDir()
	e1 := engineAt(t, root, p)
	runTurn(t, e1, "s1", "hello")
	plan1 := e1.CacheStats("s1").Plan
	writeHandover(root, "other", "m", "a note written meanwhile")

	e2 := engineAt(t, root, p) // restart
	runTurn(t, e2, "s1", "again")
	runTurn(t, e2, "s2", "new session")
	b := rec.get()
	if len(b) != 3 {
		t.Fatalf("requests = %d", len(b))
	}
	if js(b[0]["system"]) != js(b[1]["system"]) || js(b[0]["tools"]) != js(b[1]["tools"]) {
		t.Error("resumed session's prefix bytes changed across the restart")
	}
	if plan2 := e2.CacheStats("s1").Plan; plan2.Hash != plan1.Hash {
		t.Errorf("plan %s -> %s across the restart", plan1.Hash, plan2.Hash)
	}
	if !strings.Contains(js(b[2]["system"]), "a note written meanwhile") {
		t.Error("a new session did not render live")
	}
	s0, _ := b[0]["system"].([]any)
	s2, _ := b[2]["system"].([]any)
	if len(s0) != 2 || len(s2) != 2 || js(s0[0]) != js(s2[0]) {
		t.Error("the static block is not shared by sessions of the folder")
	}
}

// A model switch starts the cache cold: the first request on the new
// model is not a prefix miss.
func TestCacheTelemetryModelSwitch(t *testing.T) {
	var ct cacheTelemetry
	ad := anthropicAdapter{reports: true}
	plan := sessionPlan(ad, "s", &sessPrompt{System: "x"})
	cs := ct.mainStream("s", "a/m1", ad, plan)
	cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9000.0})
	cs = ct.mainStream("s", "a/m2", ad, plan) // the client is rebuilt for the new model
	cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9000.0})
	if st := ct.Stats("s"); st.Recent[1].Anomaly != "" || len(st.Warnings) != 0 {
		t.Fatalf("model switch flagged: %+v", st.Recent[1])
	}
	cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9000.0})
	if st := ct.Stats("s"); st.Recent[2].Anomaly != "prefix_miss" {
		t.Fatalf("a miss on the same model went unflagged: %+v", st.Recent[2])
	}
}

// The cache query over the wire, as a client asks it.
func TestCacheQuery(t *testing.T) {
	h := start(t, reply{texts: []string{"hi"}}, reply{})
	a := h.dial(t)
	a.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go", Mode: ModeBypass})
	fs := a.until(wire.KindDone)
	sess := fs[len(fs)-1].Session
	ask := func(arg string) wire.Frame {
		t.Helper()
		seq := a.send(wire.Frame{Kind: wire.KindQuery, Query: "cache", Text: arg, Session: sess})
		f := a.recv()
		if f.Kind != wire.KindResult || f.ReplyTo != seq || f.IsError {
			t.Fatalf("cache %s: %+v", arg, f)
		}
		return f
	}
	if f := ask(""); !strings.Contains(f.Output, "openai-key plan") || !strings.Contains(f.Output, "main: 1 requests") {
		t.Fatalf("cache = %q", f.Output)
	}
	var st CacheStats
	if f := ask("json"); json.Unmarshal([]byte(f.Output), &st) != nil || st.Session != sess || st.Main.Requests != 1 {
		t.Fatalf("cache json = %q", f.Output)
	}
}
