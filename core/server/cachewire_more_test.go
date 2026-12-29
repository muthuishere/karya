package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// ---- telemetry: anomaly rules ----

// A session whose every prompt is below the provider's minimum cacheable
// size caches nothing, ever: neither rule may fire, however many turns run
// (the cumulative warm prompt passes the minimum after a few turns).
func TestTelLowRatioNotOnShortPrompts(t *testing.T) {
	for _, ad := range []CacheAdapter{anthropicAdapter{reports: true}, openAIKeyAdapter{reports: true}} {
		t.Run(ad.Name(), func(t *testing.T) {
			var ct cacheTelemetry
			cs := ct.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
			small := float64(ad.MinPrefix() - 1)
			for i := 0; i < 12; i++ {
				ct.beginTurn("s")
				if ad.Name() == adapterAnthropic {
					cs.record(map[string]any{"input_tokens": small, "output_tokens": 3.0})
				} else {
					cs.record(map[string]any{"prompt_tokens": small, "completion_tokens": 3.0})
				}
			}
			if st := ct.Stats("s"); len(st.Warnings) != 0 {
				t.Fatalf("warnings on prompts below the cacheable minimum: %v", st.Warnings)
			}
		})
	}
}

// low_ratio still fires on big prompts that never hit, and only once while
// the ratio stays low; it re-arms after the ratio recovers.
func TestTelLowRatioOnceAndRearm(t *testing.T) {
	var ct cacheTelemetry
	ad := anthropicAdapter{reports: true}
	cs := ct.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
	rec := func(read, write float64) {
		ct.beginTurn("s")
		cs.observe(map[string]any{"tools": []any{"t"}, "system": "x"})
		cs.record(map[string]any{"input_tokens": 100.0, "cache_read_input_tokens": read, "cache_creation_input_tokens": write})
	}
	for i := 0; i < 8; i++ {
		rec(0, 20000) // never reads: low
	}
	low := func() int {
		n := 0
		for _, w := range ct.Stats("s").Warnings {
			if strings.Contains(w, "cache is not hitting") {
				n++
			}
		}
		return n
	}
	if low() != 1 {
		t.Fatalf("low_ratio warnings = %d, want exactly 1: %v", low(), ct.Stats("s").Warnings)
	}
	for i := 0; i < 40; i++ {
		rec(20000, 0) // recovers above 50%
	}
	if ct.Stats("s").Main.WarmRatio < 0.5 {
		t.Fatalf("ratio did not recover: %.2f", ct.Stats("s").Main.WarmRatio)
	}
	// Falls again: one huge uncached prompt (no write either, so only one
	// prefix miss crowds the bounded warning list).
	ct.beginTurn("s")
	cs.record(map[string]any{"input_tokens": 2e6})
	if low() != 2 {
		t.Fatalf("low_ratio warnings = %d after recover and fall, want 2", low())
	}
}

// prefix_miss honours the cache lifetime the plan actually sends: a session
// on an adapter that places no breakpoints (OpenAI's automatic cache, a
// few minutes of idle) is not flagged after a long pause, while an
// Anthropic session marked with 1h is flagged within the hour and not after.
func TestTelPrefixMissRespectsLifetime(t *testing.T) {
	openai := func(read float64) map[string]any {
		return map[string]any{"prompt_tokens": 50000.0, "prompt_tokens_details": map[string]any{"cached_tokens": read}}
	}
	anth := func(read float64) map[string]any {
		return map[string]any{"input_tokens": 100.0, "cache_read_input_tokens": read, "cache_creation_input_tokens": 50000.0 - read}
	}
	for _, tc := range []struct {
		name  string
		ad    CacheAdapter
		child bool
		u     func(float64) map[string]any
		idle  time.Duration
		want  string
	}{
		{"openai-key 1m idle", openAIKeyAdapter{reports: true}, false, openai, time.Minute, "prefix_miss"},
		{"openai-key 20m idle", openAIKeyAdapter{reports: true}, false, openai, 20 * time.Minute, ""},
		{"anthropic session 20m idle", anthropicAdapter{reports: true}, false, anth, 20 * time.Minute, "prefix_miss"},
		{"anthropic session 70m idle", anthropicAdapter{reports: true}, false, anth, 70 * time.Minute, ""},
		{"anthropic child 2m", anthropicAdapter{reports: true}, true, anth, 2 * time.Minute, "prefix_miss"},
		{"anthropic child 6m", anthropicAdapter{reports: true}, true, anth, 6 * time.Minute, ""},
		{"openrouter-claude session 20m", openAIBreakpointAdapter{reports: true}, false, openai, 20 * time.Minute, "prefix_miss"},
		{"implicit never", implicitAdapter{}, false, openai, time.Second, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ct cacheTelemetry
			var cs *cacheStream
			if tc.child {
				cs = ct.newStream("s", roleChild, "m", tc.ad, childPlan(tc.ad))
			} else {
				cs = ct.mainStream("s", "m", tc.ad, sessionPlan(tc.ad, "s", &sessPrompt{System: "x"}))
			}
			cs.record(tc.u(40000))
			cs.mu.Lock()
			cs.lastAt = cs.lastAt.Add(-tc.idle)
			cs.mu.Unlock()
			cs.record(tc.u(0))
			if got := ct.Stats("s").Recent[1].Anomaly; got != tc.want {
				t.Fatalf("anomaly = %q, want %q", got, tc.want)
			}
		})
	}
}

// A model switch starts the new model's loop over: its cold write is
// request 1 of a loop, so it neither counts against the warm ratio nor
// trips low_ratio when the user hops between models.
func TestTelModelHopsNoFalseLowRatio(t *testing.T) {
	var ct cacheTelemetry
	ad := anthropicAdapter{reports: true}
	plan := sessionPlan(ad, "s", &sessPrompt{System: "x"})
	turn := func(model string, read, write float64) CacheRecord {
		ct.beginTurn("s")
		cs := ct.mainStream("s", model, ad, plan)
		cs.observe(map[string]any{"tools": []any{"t"}, "system": "x"})
		cs.record(map[string]any{"input_tokens": 100.0, "cache_read_input_tokens": read, "cache_creation_input_tokens": write})
		st := ct.Stats("s")
		return st.Recent[len(st.Recent)-1]
	}
	turn("a/m1", 0, 9000)
	turn("a/m1", 9000, 50)
	for i, m := range []string{"a/m2", "a/m3", "a/m4", "a/m5"} {
		if r := turn(m, 0, 9000); r.N != 1 || r.Anomaly != "" {
			t.Fatalf("hop %d to %s: record %+v, want N=1 and no anomaly", i, m, r)
		}
	}
	if st := ct.Stats("s"); len(st.Warnings) != 0 {
		t.Fatalf("model hops raised warnings: %v (warm ratio %.2f)", st.Warnings, st.Main.WarmRatio)
	}
	// Back on m5 the cache is warm: a miss now is real.
	if r := turn("a/m5", 0, 9000); r.Anomaly != "prefix_miss" {
		t.Fatalf("miss on the same model went unflagged: %+v", r)
	}
}

// Compaction replaces the history but keeps tools and system: the next
// request reads less (only the prefix) and is not an anomaly; later
// requests read the new history again. Nothing stays flagged.
func TestTelCompactionDropIsNotAnomaly(t *testing.T) {
	var ct cacheTelemetry
	ad := anthropicAdapter{reports: true}
	cs := ct.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
	rec := func(read, write float64) {
		ct.beginTurn("s")
		cs.observe(map[string]any{"tools": []any{"t"}, "system": "x"})
		cs.record(map[string]any{"input_tokens": 100.0, "cache_read_input_tokens": read, "cache_creation_input_tokens": write})
	}
	rec(0, 9000)
	for i := 0; i < 5; i++ {
		rec(9000+float64(i)*20000, 20000)
	}
	rec(9000, 4000) // compacted: only tools+system read
	for i := 0; i < 5; i++ {
		rec(13000+float64(i)*3000, 3000)
	}
	st := ct.Stats("s")
	for _, r := range st.Recent {
		if r.Anomaly != "" {
			t.Errorf("record %d flagged %s", r.N, r.Anomaly)
		}
	}
	if len(st.Warnings) != 0 {
		t.Errorf("warnings: %v", st.Warnings)
	}
}

// Churn is logged once per distinct change, and is named on every record
// where it happens.
func TestTelChurnSystemAndBoth(t *testing.T) {
	var ct cacheTelemetry
	ad := anthropicAdapter{reports: true}
	cs := ct.newStream("s", roleChild, "m", ad, childPlan(ad))
	steps := []struct {
		tools, sys string
		want       string
	}{
		{"a", "s1", ""},
		{"a", "s2", "system"},
		{"b", "s3", "tools,system"},
		{"b", "s3", ""},
	}
	for i, s := range steps {
		cs.observe(map[string]any{"tools": []any{s.tools}, "system": s.sys})
		read := 0.0
		if i == len(steps)-1 {
			read = 9000 // unchanged prefix: it hits
		}
		cs.record(map[string]any{"input_tokens": 10.0, "cache_creation_input_tokens": 9000.0, "cache_read_input_tokens": read})
	}
	for i, r := range ct.Stats("s").Recent {
		if got := strings.Join(r.Churn, ","); got != steps[i].want {
			t.Errorf("step %d churn = %q, want %q", i, got, steps[i].want)
		}
		if r.Anomaly != "" {
			t.Errorf("step %d anomaly %q", i, r.Anomaly)
		}
	}
}

func TestUsageRecordMoreShapes(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		u                        string
		nilRec                   bool
		prompt, read, write, out int64
	}{
		{"openai no details", `{"prompt_tokens":10,"completion_tokens":2}`, false, 10, 0, 0, 2},
		{"openai details null", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":null}`, false, 10, 0, 0, 2},
		{"anthropic nulls", `{"input_tokens":5,"cache_read_input_tokens":null,"output_tokens":1}`, false, 5, 0, 0, 1},
		{"only output", `{"completion_tokens":4}`, false, 0, 0, 0, 4},
		{"zeros", `{"prompt_tokens":0,"completion_tokens":0}`, true, 0, 0, 0, 0},
		{"deepseek both", `{"prompt_tokens":100,"prompt_cache_hit_tokens":60,"prompt_cache_miss_tokens":40}`, false, 100, 60, 0, 0},
		{"openai cached wins over deepseek", `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":70},"prompt_cache_hit_tokens":60}`, false, 100, 70, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(tc.u), &m); err != nil {
				t.Fatal(err)
			}
			r := usageRecord(m)
			if tc.nilRec {
				if r != nil {
					t.Fatalf("record = %+v, want nil", r)
				}
				return
			}
			if r == nil || r.Prompt != tc.prompt || r.CacheRead != tc.read || r.CacheWrite != tc.write || r.Output != tc.out {
				t.Fatalf("record = %+v", r)
			}
		})
	}
	// json.Number values (a decoder with UseNumber) count too.
	if r := usageRecord(map[string]any{"prompt_tokens": json.Number("12"), "completion_tokens": json.Number("3")}); r == nil || r.Prompt != 12 || r.Output != 3 {
		t.Fatalf("json.Number record = %+v", r)
	}
}

// ---- the wire: both meters on one stream ----

const anthSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"cache_read_input_tokens\":900,\"cache_creation_input_tokens\":100,\"output_tokens\":1}}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"a \\\"usage\\\" word\"}}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":20}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

const openaiSSE = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1200,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n" +
	"data: [DONE]\n\n"

// readerVariants feeds a body in the shapes a network delivers it.
func readerVariants(s string) map[string]func() io.ReadCloser {
	return map[string]func() io.ReadCloser{
		"whole":   func() io.ReadCloser { return io.NopCloser(strings.NewReader(s)) },
		"onebyte": func() io.ReadCloser { return io.NopCloser(iotest.OneByteReader(strings.NewReader(s))) },
		"half":    func() io.ReadCloser { return io.NopCloser(iotest.HalfReader(strings.NewReader(s))) },
		"dataerr": func() io.ReadCloser { return io.NopCloser(iotest.DataErrReader(strings.NewReader(s))) },
	}
}

func TestMetersSeeEverySplit(t *testing.T) {
	bodies := map[string]struct {
		body    string
		ctx     int
		prompt  int64
		read    int64
		outToks int64
	}{
		"anthropic":               {anthSSE, 1050, 1050, 900, 20},
		"anthropic crlf":          {strings.ReplaceAll(anthSSE, "\n", "\r\n"), 1050, 1050, 900, 20},
		"openai":                  {openaiSSE, 1200, 1200, 1000, 5},
		"openai nospace":          {strings.ReplaceAll(openaiSSE, "data: ", "data:"), 1200, 1200, 1000, 5},
		"openai no final newline": {strings.TrimSuffix(strings.Replace(openaiSSE, "data: [DONE]\n\n", "", 1), "\n\n"), 1200, 1200, 1000, 5},
	}
	for name, b := range bodies {
		for vname, mk := range readerVariants(b.body) {
			t.Run(name+"/"+vname, func(t *testing.T) {
				var got int
				ub := &usageBody{rc: mk(), set: func(n int) { got = n }}
				var rec map[string]any
				calls := 0
				ur := &usageReader{rc: ub, sse: true, done: func(u map[string]any, _ bool) { rec = u; calls++ }}
				out, err := io.ReadAll(ur)
				if err != nil {
					t.Fatal(err)
				}
				ur.Close()
				ur.Close()
				if string(out) != b.body {
					t.Fatal("stream bytes changed passing through the meters")
				}
				if got != b.ctx {
					t.Errorf("context = %d, want %d", got, b.ctx)
				}
				if calls != 1 {
					t.Fatalf("telemetry reported %d times, want 1", calls)
				}
				r := usageRecord(rec)
				if r == nil || r.Prompt != b.prompt || r.CacheRead != b.read || r.Output != b.outToks {
					t.Errorf("record = %+v", r)
				}
			})
		}
	}
}

// A one-line JSON (non-streamed) response is read by both meters.
func TestMetersPlainJSON(t *testing.T) {
	body := `{"id":"x","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":321,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":300}}}`
	var got int
	var rec map[string]any
	ub := &usageBody{rc: io.NopCloser(iotest.OneByteReader(strings.NewReader(body))), set: func(n int) { got = n }}
	ur := &usageReader{rc: ub, done: func(u map[string]any, _ bool) { rec = u }}
	out, _ := io.ReadAll(ur)
	ur.Close()
	if string(out) != body || got != 321 {
		t.Fatalf("passthrough %v, context %d", string(out) == body, got)
	}
	if r := usageRecord(rec); r == nil || r.CacheRead != 300 {
		t.Fatalf("record %+v", r)
	}
}

// Closing before EOF (the consumer stops early) still reports what was seen,
// once; nothing is reported for a stream with no usage.
func TestMetersCloseEarlyAndNoUsage(t *testing.T) {
	half := anthSSE[:strings.Index(anthSSE, "event: content_block_delta")]
	var got int
	calls := 0
	ub := &usageBody{rc: io.NopCloser(strings.NewReader(anthSSE)), set: func(n int) { got = n }}
	ur := &usageReader{rc: ub, sse: true, done: func(map[string]any, bool) { calls++ }}
	buf := make([]byte, len(half))
	io.ReadFull(ur, buf)
	ur.Close()
	if got != 1050 || calls != 1 {
		t.Fatalf("early close: context %d, reports %d", got, calls)
	}

	calls = 0
	ur = &usageReader{rc: io.NopCloser(strings.NewReader("data: {\"choices\":[]}\n\ndata: [DONE]\n\n")), sse: true, done: func(map[string]any, bool) { calls++ }}
	io.ReadAll(ur)
	ur.Close()
	if calls != 0 {
		t.Fatalf("reported %d times for a stream with no usage", calls)
	}
}

// An over-long line (a huge content delta) is skipped by the status-bar
// meter without buffering it whole, and the usage after it still counts.
func TestUsageBodyLongLine(t *testing.T) {
	long := "data: {\"x\":\"" + strings.Repeat("a", maxLine+10) + "\",\"usage\":{\"prompt_tokens\":1}}\n"
	body := long + "data: {\"usage\":{\"prompt_tokens\":77}}\n"
	var got int
	ub := &usageBody{rc: io.NopCloser(strings.NewReader(body)), set: func(n int) { got = n }}
	io.Copy(io.Discard, ub)
	if got != 77 {
		t.Fatalf("context = %d, want 77", got)
	}
	if cap(ub.line) > 2*maxLine+4096 {
		t.Fatalf("line buffer grew to %d", cap(ub.line))
	}
}

// chained is the main client's transport as engine.go builds it: the cache
// meter over the status-bar meter over the network.
func chained(e *Toolnexus, session string, cs *cacheStream) *http.Client {
	return &http.Client{Transport: &cacheRT{base: e.tee(session).Transport, stream: cs}}
}

func newTestEngineBare() *Toolnexus { return &Toolnexus{} }

// Over real HTTP: SSE, gzip negotiated by the transport, chunked; bytes
// pass through untouched and both meters see the call exactly once.
func TestChainedMetersOverHTTP(t *testing.T) {
	isolate(t)
	cases := []struct {
		name  string
		ctype string
		gz    bool
		body  string
		ctx   int
	}{
		{"anthropic sse", "text/event-stream", false, anthSSE, 1050},
		{"openai sse gzip", "text/event-stream", true, openaiSSE, 1200},
		{"openai sse charset", "text/event-stream; charset=utf-8", false, openaiSSE, 1200},
		{"sse without content type", "", false, openaiSSE, 1200},
		{"sse labelled json", "application/json", false, openaiSSE, 1200},
		{"plain json gzip", "application/json", true, `{"usage":{"prompt_tokens":42,"completion_tokens":1}}`, 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ctype != "" {
					w.Header().Set("Content-Type", tc.ctype)
				} else {
					w.Header()["Content-Type"] = nil // no sniffing: no header at all
				}
				var out io.Writer = w
				if tc.gz && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
					w.Header().Set("Content-Encoding", "gzip")
					gw := gzip.NewWriter(w)
					defer gw.Close()
					out = gw
				}
				f, _ := w.(http.Flusher)
				for _, part := range strings.SplitAfter(tc.body, "\n") { // chunked, a write per line
					io.WriteString(out, part)
					if gw, ok := out.(*gzip.Writer); ok {
						gw.Flush()
					}
					if f != nil {
						f.Flush()
					}
				}
			}))
			defer srv.Close()
			e := newTestEngineBare()
			ad := openAIKeyAdapter{reports: true}
			cs := e.ctel.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
			resp, err := chained(e, "s", cs).Post(srv.URL, "application/json", strings.NewReader(`{"messages":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(got) != tc.body {
				t.Fatalf("body changed:\n%q\n%q", got, tc.body)
			}
			if c := e.LastContext("s"); c != tc.ctx {
				t.Errorf("status-bar context = %d, want %d", c, tc.ctx)
			}
			st := e.CacheStats("s")
			if st == nil || st.Main.Requests != 1 || st.Main.Prompt != int64(tc.ctx) {
				t.Errorf("cache meter: %+v", st)
			}
		})
	}
}

// A refused attempt (429, 529, 500) is neither a cache record nor a
// context report, even when its error body carries a usage object; the
// retry that succeeds counts once.
func TestChainedMetersSkipFailures(t *testing.T) {
	isolate(t)
	for _, code := range []int{429, 500, 529, 400} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var mu sync.Mutex
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				n++
				first := n == 1
				mu.Unlock()
				if first {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(code)
					io.WriteString(w, `{"error":{"message":"busy"},"usage":{"prompt_tokens":999999}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, openaiSSE)
			}))
			defer srv.Close()
			e := newTestEngineBare()
			e.lastCtx.Store("s", 555) // the previous call's number
			ad := openAIKeyAdapter{reports: true}
			cs := e.ctel.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
			hc := chained(e, "s", cs)
			resp, err := hc.Post(srv.URL, "application/json", strings.NewReader(`{"messages":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			io.ReadAll(resp.Body)
			resp.Body.Close()
			if c := e.LastContext("s"); c != 555 {
				t.Errorf("a failed attempt changed the context to %d", c)
			}
			if st := e.CacheStats("s"); st.Main.Requests != 0 {
				t.Errorf("failed attempt recorded: %+v", st.Main)
			}
			resp, _ = hc.Post(srv.URL, "application/json", strings.NewReader(`{"messages":[]}`))
			io.ReadAll(resp.Body)
			resp.Body.Close()
			if c := e.LastContext("s"); c != 1200 {
				t.Errorf("context = %d after the retry, want 1200", c)
			}
			if st := e.CacheStats("s"); st.Main.Requests != 1 || st.Main.Prompt != 1200 {
				t.Errorf("retry: %+v", st.Main)
			}
		})
	}
}

// A connection cut mid-stream: the reader sees an error, the bytes before
// it are passed on, and the meters do not panic or report twice.
func TestChainedMetersCutMidStream(t *testing.T) {
	isolate(t)
	head := anthSSE[:strings.Index(anthSSE, "event: message_delta")]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(anthSSE))) // promise more than is sent
		io.WriteString(w, head)
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	e := newTestEngineBare()
	ad := anthropicAdapter{reports: true}
	cs := e.ctel.mainStream("s", "m", ad, sessionPlan(ad, "s", &sessPrompt{System: "x"}))
	resp, err := chained(e, "s", cs).Post(srv.URL, "application/json", strings.NewReader(`{"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	got, rerr := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body.Close()
	if rerr == nil {
		t.Fatal("no error for a cut stream")
	}
	if string(got) != head {
		t.Fatalf("bytes before the cut changed: %q", got)
	}
	if st := e.CacheStats("s"); st.Main.Requests > 1 {
		t.Fatalf("cut stream recorded %d times", st.Main.Requests)
	}
}

// ---- the child transport: marks, keys and headers on the wire ----

type wireRec struct {
	mu      sync.Mutex
	bodies  []string
	headers []http.Header
}

func (w *wireRec) srv(t *testing.T, path string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		w.bodies = append(w.bodies, string(raw))
		w.headers = append(w.headers, r.Header.Clone())
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		io.WriteString(rw, `{"usage":{"prompt_tokens":10,"completion_tokens":1}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func childBody(style tn.ClientStyle) string {
	if style == tn.StyleAnthropic {
		return `{"model":"m","max_tokens":1024,"temperature":0.30000000000000004,"system":"you are a child","tools":[{"name":"read","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"go"},{"role":"assistant","content":"ok"},{"role":"user","content":"again"}]}`
	}
	return `{"model":"m","max_tokens":1024,"temperature":0.30000000000000004,"tools":[{"type":"function","function":{"name":"read"}}],"messages":[{"role":"system","content":"you are a child"},{"role":"user","content":"go"},{"role":"assistant","content":"ok"},{"role":"user","content":"again"}]}`
}

func TestChildTransportWire(t *testing.T) {
	isolate(t)
	or := openRouterHost
	t.Cleanup(func() { openRouterHost = or })
	for _, tc := range []struct {
		name      string
		style     tn.ClientStyle
		host      string // "" = the fake's own host
		model     string
		wantMarks int
		wantKey   bool
		untouched bool
	}{
		{"anthropic", tn.StyleAnthropic, "", "claude-x", 3, false, false},
		{"openrouter claude", tn.StyleOpenAI, "openrouter", "anthropic/claude-x", 2, true, false},
		{"openrouter other", tn.StyleOpenAI, "openrouter", "openai/gpt-x", 0, true, false},
		{"generic openai", tn.StyleOpenAI, "", "gpt-x", 0, true, false},
		{"deepseek implicit", tn.StyleOpenAI, "api.deepseek.com", "deepseek-chat", 0, false, true},
		{"gemini implicit", tn.StyleOpenAI, "generativelanguage.googleapis.com", "gemini-x", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &wireRec{}
			srv := rec.srv(t, "")
			base := srv.URL
			switch tc.host {
			case "":
			case "openrouter":
				openRouterHost = "127.0.0.1"
			default:
				// The rules read the host; requests still go to the fake.
				base = "https://" + tc.host + "/v1"
			}
			e := newTestEngineBare()
			p := Provider{BaseURL: base, Style: tc.style, Model: tc.model, Headers: map[string]string{"X-Title": "karya", "Authorization": "Bearer from-headers"}}
			rt := e.childTransport(p, "s", roleChild)
			hc := &http.Client{Transport: rt}
			for i := 0; i < 2; i++ {
				req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat", strings.NewReader(childBody(tc.style)))
				req.Header.Set("Authorization", "Bearer fake-local-key")
				resp, err := hc.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if len(rec.bodies) != 2 {
				t.Fatalf("requests = %d", len(rec.bodies))
			}
			if rec.bodies[0] != rec.bodies[1] {
				t.Errorf("same request marked differently:\n%s\n%s", rec.bodies[0], rec.bodies[1])
			}
			body := rec.bodies[0]
			if tc.untouched && body != childBody(tc.style) {
				t.Errorf("implicit adapter rewrote the body:\n%s", body)
			}
			if !strings.Contains(body, `"temperature":0.30000000000000004`) || !strings.Contains(body, `"max_tokens":1024`) {
				t.Errorf("numbers changed: %s", body)
			}
			var m map[string]any
			json.Unmarshal([]byte(body), &m)
			if n := countMarks(m); n != tc.wantMarks {
				t.Errorf("marks = %d, want %d: %s", n, tc.wantMarks, body)
			}
			if n := countMarks(m); n > maxBreakpoints {
				t.Errorf("%d marks exceed the provider limit", n)
			}
			_, hasKey := m["prompt_cache_key"]
			if hasKey != tc.wantKey {
				t.Errorf("prompt_cache_key present = %v, want %v", hasKey, tc.wantKey)
			}
			h := rec.headers[0]
			if h.Get("X-Title") != "karya" {
				t.Errorf("provider header not passed to the child: %v", h)
			}
			if h.Get("Authorization") != "Bearer fake-local-key" {
				t.Errorf("provider header overrode the request's own: %q", h.Get("Authorization"))
			}
			if st := e.CacheStats("s"); st == nil || st.Children.Requests != 2 || st.Main.Requests != 0 {
				t.Errorf("child not metered under the parent session: %+v", st)
			}
		})
	}
}

// The derived child key depends on the tools and system only: children of
// one type share it whatever their conversation, a different type differs.
func TestChildCacheKeyDerivation(t *testing.T) {
	plan := childPlan(openAIKeyAdapter{})
	key := func(body string) any {
		var m map[string]any
		json.Unmarshal([]byte(body), &m)
		openAIKeyAdapter{}.Apply(m, plan)
		return m["prompt_cache_key"]
	}
	a := key(`{"tools":[1],"messages":[{"role":"system","content":"S"},{"role":"user","content":"one"}]}`)
	b := key(`{"tools":[1],"messages":[{"role":"system","content":"S"},{"role":"user","content":"two"},{"role":"assistant","content":"x"}]}`)
	c := key(`{"tools":[2],"messages":[{"role":"system","content":"S"},{"role":"user","content":"one"}]}`)
	d := key(`{"tools":[1],"messages":[{"role":"system","content":"T"},{"role":"user","content":"one"}]}`)
	if a != b || a == c || a == d || c == d {
		t.Fatalf("keys: %v %v %v %v", a, b, c, d)
	}
	if s, _ := a.(string); !strings.HasPrefix(s, "karya-") {
		t.Fatalf("key %v", a)
	}
	// A session plan's key is the session id, verbatim.
	m := map[string]any{"messages": []any{}}
	openAIKeyAdapter{}.Apply(m, sessionPlan(openAIKeyAdapter{}, "sess-42", &sessPrompt{System: "x"}))
	if m["prompt_cache_key"] != "sess-42" {
		t.Fatalf("session key = %v", m["prompt_cache_key"])
	}
}

// Non-LLM requests, GETs and unparsable bodies pass through byte for byte.
func TestChildTransportLeavesOtherRequests(t *testing.T) {
	isolate(t)
	rec := &wireRec{}
	srv := rec.srv(t, "")
	e := newTestEngineBare()
	hc := &http.Client{Transport: e.childTransport(Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-x"}, "s", roleChild)}
	for _, b := range []string{`{"input":"embed me"}`, `not json {`, `[1,2]`, ``} {
		resp, err := hc.Post(srv.URL, "application/json", strings.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	resp, _ := hc.Get(srv.URL)
	resp.Body.Close()
	want := []string{`{"input":"embed me"}`, `not json {`, `[1,2]`, ``, ``}
	for i, w := range want {
		if rec.bodies[i] != w {
			t.Errorf("request %d body %q, want %q", i, rec.bodies[i], w)
		}
	}
}

// ---- adapter selection: hosts that look alike ----

func TestAdapterSelectionLookalikes(t *testing.T) {
	for _, tc := range []struct {
		p    Provider
		want string
	}{
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.openai.com.evil.test/v1", Model: "gpt"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://notopenrouter.ai/api/v1", Model: "anthropic/claude"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://OPENROUTER.AI/api/v1", Model: "anthropic/claude"}, adapterOpenAIBreakpoints},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://openrouter.ai:443/api/v1", Model: "Anthropic/Claude-X"}, adapterOpenAIBreakpoints},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://eu.openrouter.ai/api/v1", Model: "anthropic/claude"}, adapterOpenAIBreakpoints},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://openrouter.ai/api/v1", Model: "claude-x"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.deepseek.com.evil.test/v1", Model: "deepseek"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://API.DEEPSEEK.COM/v1", Model: "deepseek"}, adapterImplicit},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "openrouter.ai/api/v1", Model: "anthropic/claude"}, adapterOpenAIKey}, // no scheme: no host to match
		{Provider{Style: tn.StyleOpenAI, BaseURL: "://bad", Model: "anthropic/claude"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleAnthropic, BaseURL: "https://openrouter.ai/api", Model: "anthropic/claude"}, adapterAnthropic},
		{Provider{Style: "", BaseURL: "https://api.openai.com/v1"}, adapterNone},
	} {
		if got := adapterFor(tc.p).Name(); got != tc.want {
			t.Errorf("%s %s %s -> %s, want %s", tc.p.Style, tc.p.BaseURL, tc.p.Model, got, tc.want)
		}
	}
	if !adapterFor(Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.openai.com/v1"}).Reports() {
		t.Error("api.openai.com should report cache use")
	}
	if adapterFor(Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.groq.com/openai/v1"}).Reports() {
		t.Error("an unknown OpenAI-style host should not be held to cache anomalies")
	}
}

// ---- plans: the invariants for every shape ----

func TestPlanInvariantsAllShapes(t *testing.T) {
	sps := map[string]*sessPrompt{
		"nil":            nil,
		"whole":          {System: "abcdef"},
		"split":          {System: "abcdef", Static: 3},
		"static=len":     {System: "abcdef", Static: 6},
		"context":        {System: "abcdef", Context: "ctx"},
		"context+static": {System: "abcdef", Static: 3, Context: "ctx"},
	}
	ads := []CacheAdapter{anthropicAdapter{}, openAIBreakpointAdapter{}, openAIKeyAdapter{}, implicitAdapter{}, noneAdapter{}}
	for spn, sp := range sps {
		for _, ad := range ads {
			for _, child := range []bool{false, true} {
				var p *CachePlan
				if child {
					p = childPlan(ad)
				} else {
					p = sessionPlan(ad, "s", sp)
				}
				name := fmt.Sprintf("%s/%s/child=%v", spn, ad.Name(), child)
				n, floor := 0, 2
				for _, s := range p.Segments {
					if !s.Breakpoint {
						continue
					}
					n++
					if r := ttlRank(s.TTL); r > floor {
						t.Errorf("%s: %s has a longer TTL after a shorter one: %v", name, s.ID, p)
					} else {
						floor = r
					}
				}
				if n > maxBreakpoints {
					t.Errorf("%s: %d breakpoints", name, n)
				}
				if p.Hash == "" || p.Hash != p.hash() {
					t.Errorf("%s: hash not settled", name)
				}
				// The applied body never carries more marks than the plan has.
				body := map[string]any{
					"system":   "abcdef",
					"tools":    []any{map[string]any{"name": "a"}, map[string]any{"name": "b"}},
					"messages": []any{map[string]any{"role": "user", "content": "hi"}, map[string]any{"role": "assistant", "content": "yo"}, map[string]any{"role": "user", "content": "more"}},
				}
				if ad.Name() != adapterAnthropic {
					body["messages"] = append([]any{map[string]any{"role": "system", "content": "abcdef"}}, body["messages"].([]any)...)
					delete(body, "system")
				}
				ad.Apply(body, p)
				if m := countMarks(body); m > n || m > maxBreakpoints {
					t.Errorf("%s: body has %d marks, plan %d", name, m, n)
				}
			}
		}
	}
}

// A synthetic plan with every segment marked and mixed TTLs normalizes to
// the limits, keeping the transcript mark.
func TestNormalizePlanSynthetic(t *testing.T) {
	segs := []CacheSegment{
		{ID: segTools, TTL: ""}, {ID: segSystemStatic, TTL: "1h"}, {ID: segSystemSession, TTL: "1h"},
		{ID: segContext, TTL: ""}, {ID: segTranscript, TTL: "1h"},
	}
	for i := range segs {
		segs[i].Breakpoint = true
	}
	p := &CachePlan{Segments: segs}
	normalizePlan(p)
	n := 0
	for _, s := range p.Segments {
		if s.Breakpoint {
			n++
		}
	}
	if n != maxBreakpoints || p.Segment(segSystemStatic).Breakpoint || !p.Segment(segTranscript).Breakpoint {
		t.Fatalf("normalized: %+v", p.Segments)
	}
	if p.Segment(segSystemSession).TTL != "" || p.Segment(segTranscript).TTL != "" {
		t.Fatalf("1h after a 5m mark kept: %+v", p.Segments)
	}
}

// Marking never writes into the caller's values, typed or untyped.
func TestMarkingCopyOnWrite(t *testing.T) {
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	sysMsg := map[string]any{"role": "system", "content": "S"}
	user := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "u"}}}
	tool := map[string]any{"name": "t"}
	msgs := []any{sysMsg, msg{"assistant", "a"}, user}
	tools := []any{tool}
	before := js(msgs) + js(tools)
	for _, ad := range []CacheAdapter{anthropicAdapter{}, openAIBreakpointAdapter{}} {
		body := map[string]any{"messages": msgs, "tools": tools, "system": "S"}
		ad.Apply(body, sessionPlan(ad, "s", &sessPrompt{System: "S", Context: "ctx"}))
		if countMarks(body) == 0 {
			t.Errorf("%s: nothing marked", ad.Name())
		}
	}
	if after := js(msgs) + js(tools); after != before {
		t.Fatalf("caller's values changed:\n%s\n%s", before, after)
	}
}

// String reports bp TTLs, 5m for the short lifetime.
func TestPlanString(t *testing.T) {
	p := childPlan(anthropicAdapter{})
	s := p.String()
	if !strings.HasPrefix(s, "anthropic plan "+p.Hash+":") || !strings.Contains(s, "tools[bp 5m]") || strings.Contains(s, "1h") {
		t.Fatalf("child plan string %q", s)
	}
	s = sessionPlan(openAIKeyAdapter{}, "k", &sessPrompt{System: "x"}).String()
	if strings.Contains(s, "[bp") {
		t.Fatalf("key adapter plan shows breakpoints: %q", s)
	}
}

// The cache query with no session lists every session; with json it is
// parsable; an unknown session says so.
func TestRenderCacheStatsEdges(t *testing.T) {
	if got := renderCacheStats(nil); !strings.Contains(got, "no model requests") {
		t.Fatalf("nil stats %q", got)
	}
	var ct cacheTelemetry
	cs := ct.newStream("s", roleSummary, "m", anthropicAdapter{reports: true}, nil)
	for i := 0; i < 15; i++ {
		cs.record(map[string]any{"input_tokens": 10.0})
	}
	out := renderCacheStats(ct.Stats("s"))
	if !strings.Contains(out, "one-shot calls (summaries, hooks, dream): 15 requests") || strings.Count(out, "\n  turn") != 10 {
		t.Fatalf("render:\n%s", out)
	}
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(ct.Stats("s"))
	if strings.Contains(buf.String(), "warmPrompt") || strings.Contains(buf.String(), "ratioWarned") {
		t.Fatalf("private fields leaked: %s", buf.String())
	}
}
