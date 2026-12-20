package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// startWith runs a server over a provider endpoint the test scripts.
func startWith(t *testing.T, h http.HandlerFunc, pv Provider) *harness {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	pv.BaseURL, pv.Model = srv.URL, "fake"
	eng, err := NewToolnexus(context.Background(), root, pv, loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	return &harness{srv: s, addr: ln.Addr().String(), store: st, root: root}
}

// usageOf runs one turn and returns its usage frame (zero when none came).
func usageOf(t *testing.T, c *client, session, prompt string) (wire.Usage, wire.Frame) {
	t.Helper()
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: prompt, Session: session, Mode: ModeBypass})
	var u wire.Usage
	var done wire.Frame
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindUsage && f.Parent == "" {
			u = *f.Usage
		}
		done = f
	}
	if done.Status != wire.StatusOK {
		t.Fatalf("turn: %+v", done)
	}
	return u, done
}

// openAIUsage answers a tool call first, then text, each call with its own
// scripted usage (nil = the provider reports none).
func openAIUsage(usages ...map[string]any) http.HandlerFunc {
	var n atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		i := int(n.Add(1)) - 1
		w.Header().Set("Content-Type", "text/event-stream")
		if last["role"] == "tool" {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"glob\",\"arguments\":\"{\\\"pattern\\\":\\\"*.go\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		}
		if i < len(usages) && usages[i] != nil {
			b, _ := json.Marshal(map[string]any{"choices": []any{}, "usage": usages[i]})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

// The status bar's context is the newest call's prompt, not the turn's sum
// of prompts; OpenAI's prompt_tokens already include cached tokens.
func TestUsageContextIsNewestCallOpenAI(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	h := startWith(t, openAIUsage(
		map[string]any{"prompt_tokens": 1000, "completion_tokens": 10, "prompt_tokens_details": map[string]any{"cached_tokens": 800}},
		map[string]any{"prompt_tokens": 1200, "completion_tokens": 5, "prompt_tokens_details": map[string]any{"cached_tokens": 1000}},
	), Provider{Style: tn.StyleOpenAI, KeyEnv: "OPENAI_API_KEY"})
	u, _ := usageOf(t, h.dial(t), "", "list go files")
	if u.ContextTokens != 1200 {
		t.Fatalf("context = %d, want 1200 (newest call; cached not added again): %+v", u.ContextTokens, u)
	}
	if u.InputTokens != 2200 { // the turn's total stays what toolnexus summed
		t.Fatalf("input = %d, want 2200: %+v", u.InputTokens, u)
	}
	if u.ContextWindow != 0 {
		t.Fatalf("unknown window sent as %d", u.ContextWindow)
	}
}

// A provider that stops reporting usage (free OpenRouter models) leaves the
// context unknown, never the previous turn's number.
func TestUsageContextNotCarriedWhenUnreported(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	h := startWith(t, openAIUsage(
		map[string]any{"prompt_tokens": 900, "completion_tokens": 1},
		map[string]any{"prompt_tokens": 1000, "completion_tokens": 1},
		// turn 2: no usage at all
	), Provider{Style: tn.StyleOpenAI, KeyEnv: "OPENAI_API_KEY", ContextWindow: 64_000})
	c := h.dial(t)
	u, done := usageOf(t, c, "", "one")
	if u.ContextTokens != 1000 || u.ContextWindow != 64_000 {
		t.Fatalf("turn 1 = %+v", u)
	}
	u, _ = usageOf(t, c, done.Session, "two")
	if u.ContextTokens != 0 {
		t.Fatalf("turn 2 context = %d, want 0 (not reported)", u.ContextTokens)
	}
	c.send(wire.Frame{Kind: wire.KindQuery, Query: "context", Session: done.Session})
	for {
		if f := c.recv(); f.Kind == wire.KindResult {
			if !strings.Contains(f.Output, "not reported") || strings.Contains(f.Output, "1000 /") {
				t.Fatalf("/context = %q", f.Output)
			}
			break
		}
	}
}

// Anthropic's input_tokens exclude cache reads and writes: all three are
// the context. message_delta may repeat the cumulative fields; they are not
// added twice.
func TestUsageContextAnthropic(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "fake-local-key")
	for _, repeat := range []bool{false, true} {
		t.Run(fmt.Sprint("repeat=", repeat), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			h := startWith(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				ev := func(typ, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data) }
				ev("message_start", `{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","content":[],"model":"fake","usage":{"input_tokens":50,"cache_read_input_tokens":900,"cache_creation_input_tokens":100,"output_tokens":1}}}`)
				ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
				ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`)
				ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
				delta := `{"output_tokens":20}`
				if repeat {
					delta = `{"input_tokens":50,"cache_read_input_tokens":900,"cache_creation_input_tokens":100,"output_tokens":20}`
				}
				ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+delta+`}`)
				ev("message_stop", `{"type":"message_stop"}`)
			}, Provider{Style: tn.StyleAnthropic, KeyEnv: "ANTHROPIC_API_KEY"})
			u, _ := usageOf(t, h.dial(t), "", "hi")
			if u.ContextTokens != 1050 {
				t.Fatalf("context = %d, want 1050 (50 input + 900 read + 100 write): %+v", u.ContextTokens, u)
			}
			// The turn's usage is what the provider billed: the same numbers
			// the ledger records, not message_start + message_delta added.
			if u.InputTokens != 50 || u.CacheRead != 900 || u.CacheWrite != 100 || u.OutputTokens != 20 {
				t.Fatalf("turn usage = in %d read %d write %d out %d, want 50/900/100/20", u.InputTokens, u.CacheRead, u.CacheWrite, u.OutputTokens)
			}
			b, err := os.ReadFile(filepath.Join(home, ".karya", "usage", time.Now().Format("2006-01")+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var row UsageLedgerEntry
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &row); err != nil {
				t.Fatal(err)
			}
			if int64(row.Input) != u.InputTokens || int64(row.CacheRead) != u.CacheRead || int64(row.CacheWrite) != u.CacheWrite || int64(row.Output) != u.OutputTokens {
				t.Fatalf("usage frame %+v differs from the ledger row %+v", u, row)
			}
		})
	}
}

// The window comes from the model's config, else the cached model list,
// else KARYA_CONTEXT_WINDOW; unknown is 0, never 128k. Switching models
// switches it.
func TestUsageWindowFollowsModel(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-local-key")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	prov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":500,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(prov.Close)
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{"one":{"baseURL":%q,"key":"env:FAKE_KEY","models":{"m1":{"context":200000}}}}}`, prov.URL+"/v1")
	os.MkdirAll(filepath.Join(home, ".karya", "cache", "models"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	os.WriteFile(filepath.Join(home, ".karya", "cache", "models", "one.json"), []byte(`{"at":"2020-01-01T00:00:00Z","models":[{"id":"m1","context":1},{"id":"m2","context":256000},{"id":"m3"}]}`), 0o600)
	root := t.TempDir()
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	c := (&harness{srv: s, addr: ln.Addr().String()}).dial(t)
	sw := func(sess, ref string) {
		t.Helper()
		c.send(wire.Frame{Kind: wire.KindQuery, Query: "model", Text: ref, Session: sess})
		for {
			if f := c.recv(); f.Kind == wire.KindResult {
				if f.IsError {
					t.Fatalf("switch %s: %s", ref, f.Output)
				}
				return
			}
		}
	}

	u, done := usageOf(t, c, "", "a")
	sess := done.Session
	if u.ContextWindow != 200_000 || u.ContextTokens != 500 { // config wins over the list
		t.Fatalf("m1 = %+v", u)
	}
	sw(sess, "one/m2")
	if u, _ = usageOf(t, c, sess, "b"); u.ContextWindow != 256_000 { // from the cached list (TTL ignored)
		t.Fatalf("m2 = %+v", u)
	}
	if p, _ := eng.ProviderFor(sess); compactAt(p) != compactAt(Provider{}) { // a listed window is shown, not compacted to
		t.Fatalf("m2 compacts at %d, want the default %d", compactAt(p), compactAt(Provider{}))
	}
	sw(sess, "one/m3")
	if u, _ = usageOf(t, c, sess, "c"); u.ContextWindow != 0 || u.ContextTokens != 500 { // listed without a window: unknown
		t.Fatalf("m3 = %+v", u)
	}
}

func TestContextOf(t *testing.T) {
	for _, tc := range []struct {
		u    string
		want int
	}{
		{`{"prompt_tokens":1200,"prompt_tokens_details":{"cached_tokens":1000}}`, 1200},
		{`{"input_tokens":50,"cache_read_input_tokens":900,"cache_creation_input_tokens":100}`, 1050},
		{`{"input_tokens":50}`, 50},
		{`{"completion_tokens":3}`, 0},
		{`{}`, 0},
	} {
		var m map[string]any
		json.Unmarshal([]byte(tc.u), &m)
		if got := contextOf(m); got != tc.want {
			t.Errorf("contextOf(%s) = %d, want %d", tc.u, got, tc.want)
		}
	}
}
