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
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

// recorder keeps every request body a fake provider received.
type recorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	raws   []string
}

func (r *recorder) add(raw []byte) (map[string]any, int) {
	var b map[string]any
	json.Unmarshal(raw, &b)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, b)
	r.raws = append(r.raws, string(raw))
	return b, len(r.bodies)
}

func (r *recorder) get() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.bodies...)
}

// stripCache removes every cache_control (and folds a marked single text
// block back to a string) so prefixes can be compared byte for byte.
func stripCache(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, y := range x {
			if k != "cache_control" {
				out[k] = stripCache(y)
			}
		}
		// The API reads string content as one text block, so toolnexus turning
		// the marked last message into a block is not a prefix change.
		if c, ok := out["content"].([]any); ok && len(c) == 1 {
			if b, ok := c[0].(map[string]any); ok && len(b) == 2 && b["type"] == "text" {
				if s, ok := b["text"].(string); ok {
					out["content"] = s
				}
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = stripCache(y)
		}
		return out
	}
	return v
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func marked(v any) bool {
	m, _ := v.(map[string]any)
	_, ok := m["cache_control"]
	return ok
}

func lastOf(v any) any {
	a, _ := v.([]any)
	if len(a) == 0 {
		return nil
	}
	return a[len(a)-1]
}

func countMarks(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			if k == "cache_control" {
				n++
				continue
			}
			n += countMarks(y)
		}
	case []any:
		for _, y := range x {
			n += countMarks(y)
		}
	}
	return n
}

// samePrefix fails unless b's tools, system and first len(a.messages)
// messages equal a's once cache marks are stripped.
func samePrefix(t *testing.T, label string, a, b map[string]any) {
	t.Helper()
	if js(stripCache(a["tools"])) != js(stripCache(b["tools"])) {
		t.Errorf("%s: tools differ", label)
	}
	if js(stripCache(a["system"])) != js(stripCache(b["system"])) {
		t.Errorf("%s: system differs", label)
	}
	am, _ := a["messages"].([]any)
	bm, _ := b["messages"].([]any)
	if len(bm) < len(am) {
		t.Fatalf("%s: later request has fewer messages (%d < %d)", label, len(bm), len(am))
	}
	for i := range am {
		if x, y := js(stripCache(am[i])), js(stripCache(bm[i])); x != y {
			t.Errorf("%s: message %d differs:\n%s\n%s", label, i, x, y)
		}
	}
}

func newEngine(t *testing.T, p Provider) (*Toolnexus, string, *transcript.Store) {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("KARYA_CROSSMEM", "off") // a background refresh would race the comparison
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	e, err := NewToolnexus(context.Background(), root, p, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(); st.Close() })
	return e, root, st
}

func runTurn(t *testing.T, e *Toolnexus, session, prompt string) {
	t.Helper()
	ch, err := e.Stream(context.Background(), session, prompt, TurnHooks{Mode: ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == "error" {
			t.Fatalf("turn error: %v", ev.Err)
		}
	}
}

// openAIToolThenText: a turn's first request calls glob, the continuation
// answers in text.
func openAIToolThenText(t *testing.T, rec *recorder) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		w.Header().Set("Content-Type", "text/event-stream")
		if last["role"] == "user" && strings.Contains(fmt.Sprint(last["content"]), "use a tool") {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"glob\",\"arguments\":\"{\\\"pattern\\\":\\\"*.none\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1,\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// OpenRouter serving a Claude model caches only marked content: every request
// carries a breakpoint on the system message plus the automatic one, the
// shared prefix stays byte-identical, and the stored history stays unmarked.
func TestOpenRouterAnthropicCacheMarks(t *testing.T) {
	old := openRouterHost
	openRouterHost = "127.0.0.1"
	t.Cleanup(func() { openRouterHost = old })
	rec := &recorder{}
	srv := openAIToolThenText(t, rec)
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "anthropic/claude-test", KeyValue: "fake-key"})

	runTurn(t, e, "s1", "please use a tool")
	runTurn(t, e, "s1", "and again")
	bodies := rec.get()
	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3", len(bodies))
	}
	for i, b := range bodies {
		if _, ok := b["cache_control"]; ok {
			t.Errorf("request %d: top-level cache_control sent", i+1)
		}
		msgs, _ := b["messages"].([]any)
		first, _ := msgs[0].(map[string]any)
		if first["role"] != "system" || !marked(lastOf(first["content"])) {
			t.Errorf("request %d: system message not marked", i+1)
		}
		lastUser := map[string]any{}
		for j := len(msgs) - 1; j > 0; j-- {
			if m, _ := msgs[j].(map[string]any); m["role"] == "user" {
				lastUser = m
				break
			}
		}
		if p, _ := lastOf(lastUser["content"]).(map[string]any); !marked(p) || p["cache_control"].(map[string]any)["ttl"] != "1h" {
			t.Errorf("request %d: latest user message not marked 1h", i+1)
		}
		// the system prompt's two blocks, the prompt, and a tool result after it
		want := 3
		if m, _ := lastOf(b["messages"]).(map[string]any); m["role"] == "tool" && m["content"] != "" { // an empty result cannot carry a mark
			want = 4
			if p, _ := lastOf(m["content"]).(map[string]any); ttlOfMark(p) != "5m" {
				t.Errorf("request %d: tool result not marked 5m: %s", i+1, js(m))
			}
		}
		if n := countMarks(b); n != want {
			t.Errorf("request %d: %d breakpoints, want %d", i+1, n, want)
		}
		if b["prompt_cache_key"] != "s1" {
			t.Errorf("request %d: prompt_cache_key = %v, want the session id", i+1, b["prompt_cache_key"])
		}
	}
	samePrefix(t, "tool loop", bodies[0], bodies[1])
	samePrefix(t, "next turn", bodies[1], bodies[2])
	hist, _ := st.Get("s1")
	if strings.Contains(js(hist), "cache_control") {
		t.Error("cache_control leaked into the stored history")
	}
}

// A direct OpenAI-style provider (not OpenRouter/Claude) is left to toolnexus:
// no cache_control anywhere, prompt_cache_key per session.
func TestOpenAIStyleNoCacheControl(t *testing.T) {
	rec := &recorder{}
	srv := openAIToolThenText(t, rec)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "gpt-test", KeyValue: "fake-key"})
	runTurn(t, e, "s1", "hello")
	for _, raw := range rec.raws {
		if strings.Contains(raw, "cache_control") {
			t.Fatal("cache_control sent to a plain OpenAI-style provider")
		}
	}
	if b := rec.get()[0]; b["prompt_cache_key"] != "s1" {
		t.Fatalf("prompt_cache_key = %v", b["prompt_cache_key"])
	}
}

// A session's client can be rebuilt mid-session (a command key aging out, a
// provider reload). The system prompt must not change when it is: a new
// handover note written meanwhile would otherwise bust the whole cache.
// OpenAI style keeps the system message in the stored history; Anthropic
// style rebuilds it from the client each request, so it is the one at risk.
func TestSystemPromptStableAcrossClientRebuild(t *testing.T) {
	t.Run("openai", func(t *testing.T) {
		rec := &recorder{}
		srv := openAIToolThenText(t, rec)
		systemAcrossRebuild(t, rec, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "gpt-test", KeyValue: "fake-key"},
			func(b map[string]any) string { return js(b["messages"].([]any)[0]) })
	})
	t.Run("anthropic", func(t *testing.T) {
		rec := &recorder{}
		srv := anthropicFake(t, rec)
		systemAcrossRebuild(t, rec, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"},
			func(b map[string]any) string { return js(stripCache(b["system"])) })
	})
}

func systemAcrossRebuild(t *testing.T, rec *recorder, p Provider, sys func(map[string]any) string) {
	e, root, _ := newEngine(t, p)
	runTurn(t, e, "s1", "hello")
	if err := os.MkdirAll(filepath.Join(root, ".karya"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HandoverPath(root), []byte("# Handover\nwritten by another session meanwhile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.cmu.Lock() // what the dynamic-key path and a provider reload do
	delete(e.clients, "s1")
	e.cmu.Unlock()
	runTurn(t, e, "s1", "again")
	runTurn(t, e, "s2", "new session") // a new session does read the note

	bodies := rec.get()
	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3", len(bodies))
	}
	if sys(bodies[0]) != sys(bodies[1]) {
		t.Error("system prompt changed when the session's client was rebuilt")
	}
	if !strings.Contains(sys(bodies[2]), "written by another session meanwhile") {
		t.Error("a new session did not get the handover note")
	}
}

// anthropicFake streams Messages API answers. A turn's first request gets an
// empty text block plus a glob call (the empty block is what scrubEmptyText
// removes); the continuation and later turns get text.
func anthropicFake(t *testing.T, rec *recorder) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		toolTurn := strings.Contains(js(last["content"]), "use a tool")
		ev := func(v any) { fmt.Fprintf(w, "event: x\ndata: %s\n\n", js(v)) }
		if body["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			content := []any{map[string]any{"type": "text", "text": "done"}}
			stop := "end_turn"
			if toolTurn {
				content = []any{map[string]any{"type": "tool_use", "id": "tu1", "name": "echo", "input": map[string]any{"s": "x"}}}
				stop = "tool_use"
			}
			fmt.Fprint(w, js(map[string]any{"id": "m", "type": "message", "role": "assistant", "content": content, "stop_reason": stop,
				"usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		ev(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]any{"input_tokens": 10, "output_tokens": 0}}})
		if toolTurn {
			ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			ev(map[string]any{"type": "content_block_stop", "index": 0})
			ev(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "tu1", "name": "glob", "input": map[string]any{}}})
			ev(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"pattern":"*.none"}`}})
			ev(map[string]any{"type": "content_block_stop", "index": 1})
			ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 3}})
		} else {
			ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}})
			ev(map[string]any{"type": "content_block_stop", "index": 0})
			ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 1}})
		}
		ev(map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The main session on Anthropic: toolnexus marks the prefix; Karya's
// BeforeLLM steps (compaction, the empty-text scrub) must keep it
// byte-stable through a tool loop and across turns, within 4 breakpoints,
// and the store must stay unmarked.
func TestAnthropicSessionPrefixStable(t *testing.T) {
	rec := &recorder{}
	srv := anthropicFake(t, rec)
	e, _, st := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"})
	runTurn(t, e, "s1", "please use a tool")
	runTurn(t, e, "s1", "and again")
	runTurn(t, e, "s1", "please use a tool once more")
	bodies := rec.get()
	if len(bodies) != 5 {
		t.Fatalf("requests = %d, want 5", len(bodies))
	}
	for i, b := range bodies {
		if !marked(lastOf(b["tools"])) || !marked(lastOf(b["system"])) {
			t.Errorf("request %d: tools/system not marked", i+1)
		}
		lm, _ := lastOf(b["messages"]).(map[string]any)
		if !marked(lastOf(lm["content"])) {
			t.Errorf("request %d: last message not marked", i+1)
		}
		if n := countMarks(b); n > 4 {
			t.Errorf("request %d: %d cache breakpoints, the API allows 4", i+1, n)
		}
		if i > 0 {
			samePrefix(t, fmt.Sprintf("request %d vs %d", i, i+1), bodies[i-1], b)
		}
	}
	hist, _ := st.Get("s1")
	if strings.Contains(js(hist), "cache_control") {
		t.Error("cache_control leaked into the stored history")
	}
}

// Sub-agents run through the agents runtime, whose client has no
// PromptCache: Karya's transport must mark their requests, keep the prefix
// byte-stable, and leave the turn working.
func TestChildRequestsCarryCacheMarks(t *testing.T) {
	rec := &recorder{}
	srv := anthropicFake(t, rec)
	e := &Toolnexus{provider: Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-key"}}
	echo := tn.Tool{Name: "echo", Description: "echo s", Hints: &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"s": map[string]any{"type": "string"}}},
		Execute: func(args map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: fmt.Sprint(args["s"])}, nil
		}}
	a := agents.New("task", agents.Spec{Does: "test", Soul: subagentSoul, Tools: []tn.Tool{echo}})
	res, err := a.AsTool(e.childOptions(nil)).Execute(map[string]any{"prompt": "please use a tool"}, nil)
	if err != nil || res.IsError || !strings.Contains(res.Output, "done") {
		t.Fatalf("child run: %v %+v", err, res)
	}
	bodies := rec.get()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	for i, b := range bodies {
		if !marked(lastOf(b["tools"])) || !marked(lastOf(b["system"])) {
			t.Errorf("child request %d: tools/system not marked: %s", i+1, rec.raws[i][:min(300, len(rec.raws[i]))])
		}
		lm, _ := lastOf(b["messages"]).(map[string]any)
		if !marked(lastOf(lm["content"])) {
			t.Errorf("child request %d: last message not marked", i+1)
		}
		sb, _ := lastOf(b["system"]).(map[string]any)
		if cc, _ := sb["cache_control"].(map[string]any); cc != nil && cc["ttl"] != nil {
			t.Errorf("child request %d: ttl %v, want the default 5 minutes", i+1, cc["ttl"])
		}
	}
	samePrefix(t, "child loop", bodies[0], bodies[1])
}

// Copy-on-write: marking never writes into the maps it was given.
func TestMarkAnthropicCopiesOnWrite(t *testing.T) {
	msg := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hi"}}}
	tool := map[string]any{"name": "t"}
	body := map[string]any{"tools": []any{tool}, "system": "sys", "messages": []any{msg}}
	markAnthropic(body, "")
	if countMarks(body) != 3 {
		t.Fatalf("marks = %d, want 3", countMarks(body))
	}
	if countMarks(msg)+countMarks(tool) != 0 {
		t.Fatal("marking mutated the caller's maps")
	}
}

// A child's OpenAI-style usage reports its cached prompt tokens.
func TestRespUsageOpenAICached(t *testing.T) {
	u := respUsage(map[string]any{"usage": map[string]any{"prompt_tokens": 100.0, "completion_tokens": 5.0,
		"prompt_tokens_details": map[string]any{"cached_tokens": 80.0}}})
	if u == nil || u.CacheReadTokens != 80 || u.PromptTokens != 100 {
		t.Fatalf("usage = %+v, want 80 cached of 100", u)
	}
}

// The gate fires for the provider the registry builds for
// "openrouter/anthropic/<model>" (providers.go: openai style, openrouter.ai).
func TestOpenRouterGateMatchesRegistryShape(t *testing.T) {
	p := Provider{BaseURL: "https://openrouter.ai/api/v1", Style: tn.StyleOpenAI, Model: "anthropic/claude-x"}
	if !openRouterAnthropic(p) {
		t.Fatal("OpenRouter + anthropic/ model not recognised")
	}
	for _, q := range []Provider{
		{BaseURL: "https://openrouter.ai/api/v1", Style: tn.StyleOpenAI, Model: "openai/gpt-x"},
		{BaseURL: "https://api.openai.com/v1", Style: tn.StyleOpenAI, Model: "anthropic/claude-x"},
		{BaseURL: "https://notopenrouter.ai.example/v1", Style: tn.StyleOpenAI, Model: "anthropic/claude-x"},
	} {
		if openRouterAnthropic(q) {
			t.Errorf("gate fired for %+v", q)
		}
	}
}
