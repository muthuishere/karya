package server

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
)

// isolate keeps a test off the real home, cross-session memory and the web.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KARYA_CROSSMEM", "off")
	t.Setenv("KARYA_WEB", "off")
	return home
}

// A tool result that echoes the provider key in any encoding is redacted,
// whatever its length.
func TestRedactProviderKeyAnyLength(t *testing.T) {
	isolate(t)
	key := "fake-local-key-0123456789abcdef"
	p := Provider{KeyValue: key}
	for _, tc := range []struct {
		name, out string
		want      bool // redaction expected
	}{
		{"raw", key, true},
		{"raw in long", strings.Repeat("x", 100) + key, true},
		{"base64 short", base64.StdEncoding.EncodeToString([]byte(key)), true},
		{"base64 unpadded", base64.RawStdEncoding.EncodeToString([]byte(key + "?>")), false}, // a different value: not the key
		{"hex upper", strings.ToUpper(hex.EncodeToString([]byte(key))), true},
		{"hex short", hex.EncodeToString([]byte(key)), true},
		{"query escaped", "k=" + url.QueryEscape(key+"/x"), true},
		{"unrelated short", "ok", false},
		{"unrelated long", strings.Repeat("y", 200), false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ov := redact(p, tn.ToolResult{Output: tc.out})
			if (ov != nil) != tc.want {
				t.Fatalf("redacted = %v, want %v (output %q)", ov != nil, tc.want, tc.out)
			}
			if ov != nil && (strings.Contains(ov.Result.Output, key) || strings.Contains(ov.Result.Output, base64.StdEncoding.EncodeToString([]byte(key)))) {
				t.Fatalf("key survives: %q", ov.Result.Output)
			}
		})
	}
	if redact(Provider{}, tn.ToolResult{Output: key}) != nil {
		t.Fatal("redacted with no key held")
	}
}

// A prompt hook's one-shot model call is metered under its session (and
// not marked: one request never reads its own write).
func TestHookPromptIsMetered(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := anthropicFake(t, rec)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key"})
	out, err := hookRuntime{e}.Prompt(context.Background(), "s9", "", "check things", "is this fine?")
	if err != nil || out != "done" {
		t.Fatalf("prompt hook: %q %v", out, err)
	}
	st := e.CacheStats("s9")
	if st == nil || st.Other.Requests != 1 || st.Main.Requests != 0 || st.Recent[0].Role != roleHook {
		t.Fatalf("hook call not metered under its session: %+v", st)
	}
	if b := rec.get(); len(b) != 1 || countMarks(b[0]) != 0 {
		t.Fatalf("hook call marked: %v", b)
	}
}

// The dream pass is metered under its own name and listed by the cache
// query without a blank session id.
func TestDreamIsMetered(t *testing.T) {
	e := memEngine(t)
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	var calls atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls.Add(1)
		plan := js(`{"memories":[{"file":"all.md","title":"All","hook":"h","body":"merged"}]}`)
		usage := `{"prompt_tokens":2000,"completion_tokens":30}`
		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}]}\n\n", plan)
			fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\ndata: [DONE]\n\n", usage)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":%s}`, plan, usage)
	}))
	t.Cleanup(llm.Close)
	e.provider = Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}
	seedMemory(t, e)
	if _, err := e.Dream(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	st := e.CacheStats(dreamSession)
	if calls.Load() != 1 || st == nil || st.Other.Requests != 1 || st.Other.Prompt != 2000 || st.Recent[0].Role != roleDream {
		t.Fatalf("dream call not metered: calls %d, %+v", calls.Load(), st)
	}
	for _, id := range e.ctel.sessionIDs() {
		if id == "" {
			t.Fatal("a blank session id in the cache listing")
		}
	}
}

// anthropicLong is an Anthropic Messages fake that answers every streamed
// call with a long text (so the history grows past a small window) and
// every non-streamed call (the summary) with a short summary. usage gets
// the streamed call's number and whether a summary came just before it.
func anthropicLong(t *testing.T, rec *recorder, usage func(n int, afterSummary bool) map[string]any) *httptest.Server {
	var mu sync.Mutex
	n, summarized := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		if body["stream"] != true {
			mu.Lock()
			summarized = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, js(map[string]any{"id": "m", "type": "message", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "summary of the work so far"}}, "stop_reason": "end_turn",
				"usage": map[string]any{"input_tokens": 3000, "output_tokens": 20}}))
			return
		}
		mu.Lock()
		n++
		u := usage(n, summarized)
		summarized = false
		mu.Unlock()
		ev := func(v any) { fmt.Fprintf(w, "event: x\ndata: %s\n\n", js(v)) }
		w.Header().Set("Content-Type", "text/event-stream")
		ev(map[string]any{"type": "message_start", "message": map[string]any{"usage": u}})
		ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": strings.Repeat("a long answer line. ", 60)}})
		ev(map[string]any{"type": "content_block_stop", "index": 0})
		ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 300}})
		ev(map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A streamed call's reported size anchors the compaction count (its usage
// is not in the hook's response object, only on the wire).
func TestCompactionAnchorFromStreamedUsage(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	srv := usageFake(t, rec, func(n int) [3]int { return [3]int{100, 5000, 0} })
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key"})
	runTurn(t, e, "s1", "x")
	if a := e.anchors.get("s1"); a.tokens != 5100 || a.n == 0 {
		t.Fatalf("anthropic anchor = %+v, want the reported 5100", a)
	}
	srv2 := openAIToolThenText(t, rec)
	e2, _, _ := newEngine(t, Provider{BaseURL: srv2.URL, Style: tn.StyleOpenAI, Model: "gpt", KeyValue: "fake-local-key"})
	runTurn(t, e2, "s1", "x")
	if a := e2.anchors.get("s1"); a.tokens != 10 {
		t.Fatalf("openai anchor = %+v, want the reported 10", a)
	}
}

// Compaction swaps the history; the cached prefix (tools and system, marks
// included) goes out byte-identical before and after, the summary call is
// metered as a one-shot and not marked, and the one request after it reads
// less from the cache (the prefix only) without being flagged.
func TestPrefixStableAcrossCompaction(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	const prefix = 6000 // tools + system: what survives a compaction in the cache
	hist := 0
	srv := anthropicLong(t, rec, func(n int, afterSummary bool) map[string]any {
		if afterSummary {
			hist = 0 // the history was replaced: only the prefix is read
			return map[string]any{"input_tokens": 50, "cache_read_input_tokens": prefix, "cache_creation_input_tokens": 400, "output_tokens": 1}
		}
		if n == 1 {
			return map[string]any{"input_tokens": 50, "cache_read_input_tokens": 0, "cache_creation_input_tokens": prefix, "output_tokens": 1}
		}
		read := prefix + hist
		hist += 400
		return map[string]any{"input_tokens": 50, "cache_read_input_tokens": read, "cache_creation_input_tokens": 400, "output_tokens": 1}
	})
	p := Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", ContextWindow: prefix + 1500, CompactFraction: 1}
	e, _, _ := newEngine(t, p)
	for i := 0; i < 8; i++ {
		runTurn(t, e, "s1", fmt.Sprintf("question %d about the layout", i))
	}
	bodies := rec.get()
	var main, summaries []map[string]any
	for _, b := range bodies {
		if b["stream"] == true {
			main = append(main, b)
		} else {
			summaries = append(summaries, b)
		}
	}
	if len(summaries) == 0 {
		t.Fatalf("no compaction happened in %d requests", len(bodies))
	}
	for i := 1; i < len(main); i++ {
		if js(main[0]["tools"]) != js(main[i]["tools"]) || js(main[0]["system"]) != js(main[i]["system"]) {
			t.Fatalf("request %d: cached prefix bytes changed (compaction must not touch tools/system)", i)
		}
		if n := countMarks(main[i]); n > maxBreakpoints {
			t.Fatalf("request %d has %d marks", i, n)
		}
	}
	for _, s := range summaries {
		if countMarks(s) != 0 {
			t.Fatalf("summary call marked: %s", js(s))
		}
	}
	st := e.CacheStats("s1")
	if st.Other.Requests != len(summaries) || st.Main.Requests != len(main) {
		t.Fatalf("metering: main %d/%d, other %d/%d", st.Main.Requests, len(main), st.Other.Requests, len(summaries))
	}
	for _, r := range st.Recent {
		if r.Anomaly != "" {
			t.Errorf("flagged after compaction: %+v", r)
		}
	}
	if len(st.Warnings) != 0 {
		t.Errorf("warnings: %v", st.Warnings)
	}
}

// /model away and back: the original model's requests carry the same
// prefix bytes and plan as before the switch, and no request is flagged.
func TestPrefixStableAcrossModelSwitchBack(t *testing.T) {
	home := isolate(t)
	t.Setenv("FAKE_KEY", "fake-local-key")
	t.Setenv("PATH", t.TempDir())
	rec := &recorder{}
	srv := usageFake(t, rec, func(n int) [3]int {
		if n == 1 || n == 2 { // each model's first call writes its prefix
			return [3]int{100, 0, 9000}
		}
		return [3]int{100, 9000, 200} // back on m1 within the hour: it hits
	})
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{"one":{"style":"anthropic","baseURL":%q,"key":"env:FAKE_KEY","models":{"m1":{"context":200000},"m2":{"context":100000}}}}}`, srv.URL)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	if err := os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	e, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(); st.Close() })
	if err := e.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "one")
	plan1 := e.CacheStats("s1").Plan
	if _, err := e.SetModel("s1", "one/m2"); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "two")
	if w := e.ContextWindowFor("s1"); w != 100000 {
		t.Fatalf("window after switch = %d", w)
	}
	if _, err := e.SetModel("s1", "one/m1"); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "three")
	if c := e.LastContext("s1"); c != 9300 {
		t.Fatalf("status-bar context through the session client = %d, want 9300", c)
	}
	b := rec.get()
	if len(b) != 3 {
		t.Fatalf("requests = %d", len(b))
	}
	if b[0]["model"] != "m1" || b[1]["model"] != "m2" || b[2]["model"] != "m1" {
		t.Fatalf("models: %v %v %v", b[0]["model"], b[1]["model"], b[2]["model"])
	}
	if js(b[0]["tools"]) != js(b[2]["tools"]) || js(b[0]["system"]) != js(b[2]["system"]) {
		t.Fatal("prefix bytes changed after switching back")
	}
	samePrefix(t, "m1 -> m2", b[0], b[1])
	samePrefix(t, "m2 -> m1", b[1], b[2])
	if plan3 := e.CacheStats("s1").Plan; plan3.Hash != plan1.Hash {
		t.Fatalf("plan %s -> %s after switching back", plan1.Hash, plan3.Hash)
	}
	if w := e.ContextWindowFor("s1"); w != 200000 {
		t.Fatalf("window after switching back = %d", w)
	}
	st2 := e.CacheStats("s1")
	for _, r := range st2.Recent {
		if r.Anomaly != "" {
			t.Fatalf("flagged across a switch: %+v", r)
		}
	}
	if len(st2.Recent) != 3 || st2.Recent[2].CacheRead != 9000 || st2.Recent[1].N != 1 {
		t.Fatalf("records across the switch: %+v", st2.Recent)
	}
}

// The status-bar meter is per session: one session's call never sets or
// clears another's number.
func TestLastContextPerSession(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, openaiSSE)
	}))
	defer srv.Close()
	e := newTestEngineBare()
	e.lastCtx.Store("b", 42)
	resp, err := e.tee("a").Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if e.LastContext("a") != 1200 || e.LastContext("b") != 42 || e.LastContext("c") != 0 {
		t.Fatalf("a=%d b=%d c=%d", e.LastContext("a"), e.LastContext("b"), e.LastContext("c"))
	}
}

// The advisor on its own model goes through the child transport:
// marks from the adapter, the provider's headers, metered as children.
func TestAdvisorWire(t *testing.T) {
	home := isolate(t)
	t.Setenv("FAKE_KEY", "fake-local-key")
	rec := &recorder{}
	var hmu sync.Mutex
	var hdrs []http.Header
	fake := anthropicFake(t, rec)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hmu.Lock()
		hdrs = append(hdrs, r.Header.Clone())
		hmu.Unlock()
		fake.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{"one":{"style":"anthropic","baseURL":%q,"key":"env:FAKE_KEY","headers":{"X-Org":"acme"}}}}`, srv.URL)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	root := t.TempDir()
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	e := &Toolnexus{root: root}
	if err := e.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	p, _ := e.ProviderFor("s1")
	o := e.optionsFor(subagentType{Name: advisorName, Model: "one/strong"})(toolCtx("s1", p))
	if o.Transport == nil {
		t.Fatal("advisor has no transport")
	}
	body := `{"model":"strong","system":"advise","tools":[{"name":"read","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"q"}]}`
	resp, err := (&http.Client{Transport: o.Transport}).Post(srv.URL+"/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	b := rec.get()
	if len(b) != 1 || countMarks(b[0]) == 0 {
		t.Fatalf("advisor request unmarked: %v", b)
	}
	if hdrs[0].Get("X-Org") != "acme" {
		t.Fatalf("advisor request lacks the provider header: %v", hdrs[0])
	}
	if st := e.CacheStats("s1"); st == nil || st.Children.Requests != 1 {
		t.Fatalf("advisor not metered as a child: %+v", st)
	}
}

// An exec provider's window comes from its model config, like any model;
// an ACP agent never reports a context, so none is shown for it.
func TestExecAndACPWindow(t *testing.T) {
	home := isolate(t)
	cfg := `{"model":"ex/deep","provider":{"ex":{"kind":"exec","command":["sh"],"models":{"deep":{"context":200000},"fast":{}}},"ag":{"kind":"acp","command":["sh"]}}}`
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	root := t.TempDir()
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	e := &Toolnexus{root: root}
	for _, tc := range []struct {
		ref  string
		want int
	}{{"ex/deep", 200000}, {"ex/fast", 0}, {"ag/default", 0}} {
		p, err := e.fromRef(reg, tc.ref)
		if err != nil {
			t.Fatalf("%s: %v", tc.ref, err)
		}
		if got := p.shownWindow(); got != tc.want {
			t.Errorf("%s window = %d, want %d", tc.ref, got, tc.want)
		}
	}
	if e.LastContext("acp-session") != 0 {
		t.Fatal("a context for a session that never reported one")
	}
}

// A hook agent (a read-only verifier) runs on the session's model through
// the child transport: its requests carry the adapter's marks and the
// provider's headers, and are metered as children of the session.
func TestHookAgentWire(t *testing.T) {
	isolate(t)
	rec := &recorder{}
	fake := anthropicFake(t, rec)
	var hmu sync.Mutex
	var hdrs []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hmu.Lock()
		hdrs = append(hdrs, r.Header.Clone())
		hmu.Unlock()
		fake.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key", Headers: map[string]string{"X-Org": "acme"}})
	out, err := hookRuntime{e}.Agent(context.Background(), "s7", "", "verify the change")
	if err != nil || !strings.Contains(out, "done") {
		t.Fatalf("hook agent: %q %v", out, err)
	}
	b := rec.get()
	if len(b) == 0 || countMarks(b[0]) == 0 || countMarks(b[0]) > maxBreakpoints {
		t.Fatalf("hook agent request marks: %v", b)
	}
	hmu.Lock()
	defer hmu.Unlock()
	if hdrs[0].Get("X-Org") != "acme" {
		t.Fatalf("hook agent request lacks the provider header: %v", hdrs[0])
	}
	if st := e.CacheStats("s7"); st == nil || st.Children.Requests != len(b) {
		t.Fatalf("hook agent not metered as a child: %+v", st)
	}
}
