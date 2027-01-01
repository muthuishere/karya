package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

// The rules pick one adapter per (style, host, model).
func TestAdapterSelection(t *testing.T) {
	for _, c := range []struct {
		p    Provider
		want string
	}{
		{Provider{Style: tn.StyleAnthropic, BaseURL: "https://api.anthropic.com/v1", Model: "claude-x"}, adapterAnthropic},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-x"}, adapterOpenAIBreakpoints},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://openrouter.ai/api/v1", Model: "openai/gpt-x"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.openai.com/v1", Model: "anthropic/claude-x"}, adapterOpenAIKey},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat"}, adapterImplicit},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-x"}, adapterImplicit},
		{Provider{Style: tn.StyleOpenAI, BaseURL: "http://localhost:11434/v1", Model: "llama"}, adapterOpenAIKey},
		{Provider{Style: "gemini", BaseURL: "https://x"}, adapterNone},
	} {
		if got := adapterFor(c.p).Name(); got != c.want {
			t.Errorf("%s %s %s: adapter %s, want %s", c.p.Style, c.p.BaseURL, c.p.Model, got, c.want)
		}
	}
}

func testBody(openai bool) map[string]any {
	tools := []any{map[string]any{"name": "a"}, map[string]any{"name": "b"}}
	msgs := []any{
		map[string]any{"role": "user", "content": "first"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "latest"}}},
	}
	if openai {
		return map[string]any{"tools": tools, "messages": append([]any{map[string]any{"role": "system", "content": "STATICSESSION"}}, msgs...)}
	}
	return map[string]any{"tools": tools, "system": "STATICSESSION", "messages": msgs}
}

func ttlOfMark(v any) string {
	m, _ := v.(map[string]any)
	cc, _ := m["cache_control"].(map[string]any)
	if cc == nil {
		return "none"
	}
	s, _ := cc["ttl"].(string)
	if s == "" {
		return "5m"
	}
	return s
}

// Table-driven: where each adapter puts its marks, with which lifetime,
// and which key it sends.
func TestAdapterMarks(t *testing.T) {
	split := &sessPrompt{System: "STATICSESSION", Static: 6}
	ctx := &sessPrompt{System: "STATIC", Context: "CTX"}
	anth := adapterFor(Provider{Style: tn.StyleAnthropic})
	orA := openAIBreakpointAdapter{reports: true}
	key := openAIKeyAdapter{}
	for _, c := range []struct {
		name   string
		plan   *CachePlan
		openai bool
		check  func(t *testing.T, b map[string]any)
	}{
		{"anthropic session split", sessionPlan(anth, "s1", split), false, func(t *testing.T, b map[string]any) {
			sys := b["system"].([]any)
			if len(sys) != 2 || sys[0].(map[string]any)["text"] != "STATIC" || ttlOfMark(sys[0]) != "1h" || ttlOfMark(sys[1]) != "1h" {
				t.Errorf("system = %s", js(b["system"]))
			}
			if ttlOfMark(lastOf(b["tools"])) != "1h" || ttlOfMark(lastOf(lastOf(b["messages"]).(map[string]any)["content"])) != "1h" {
				t.Error("tools or transcript not marked 1h")
			}
			if countMarks(b) != 4 || b["prompt_cache_key"] != nil {
				t.Errorf("marks %d key %v", countMarks(b), b["prompt_cache_key"])
			}
		}},
		{"anthropic session context", sessionPlan(anth, "s1", ctx), false, func(t *testing.T, b map[string]any) {
			first := b["messages"].([]any)[0].(map[string]any)["content"].([]any)
			if first[0].(map[string]any)["text"] != "CTX" || ttlOfMark(first[0]) != "1h" {
				t.Errorf("context block = %s", js(first))
			}
			if len(b["system"].([]any)) != 1 || countMarks(b) != 4 {
				t.Errorf("system %s, %d marks", js(b["system"]), countMarks(b))
			}
		}},
		{"anthropic child", childPlan(anth), false, func(t *testing.T, b map[string]any) {
			if countMarks(b) != 3 || ttlOfMark(lastOf(b["system"])) != "5m" || ttlOfMark(lastOf(b["tools"])) != "5m" {
				t.Errorf("child marks: %s", js(b))
			}
		}},
		{"openai breakpoints session", sessionPlan(orA, "s1", split), true, func(t *testing.T, b map[string]any) {
			msgs := b["messages"].([]any)
			if ttlOfMark(lastOf(msgs[0].(map[string]any)["content"])) != "1h" || ttlOfMark(lastOf(msgs[3].(map[string]any)["content"])) != "1h" {
				t.Errorf("marks: %s", js(msgs))
			}
			sys := msgs[0].(map[string]any)["content"].([]any)
			if len(sys) != 2 || sys[0].(map[string]any)["text"] != "STATIC" || ttlOfMark(sys[0]) != "1h" {
				t.Errorf("system = %s", js(sys))
			}
			if countMarks(b) != 3 || b["prompt_cache_key"] != "s1" || marked(lastOf(b["tools"])) {
				t.Errorf("marks %d key %v", countMarks(b), b["prompt_cache_key"])
			}
		}},
		{"openai breakpoints child", childPlan(orA), true, func(t *testing.T, b map[string]any) {
			k, _ := b["prompt_cache_key"].(string)
			if countMarks(b) != 2 || ttlOfMark(lastOf(b["messages"].([]any)[0].(map[string]any)["content"])) != "5m" || !strings.HasPrefix(k, "karya-") {
				t.Errorf("child: %d marks key %q", countMarks(b), k)
			}
		}},
		{"openai key", sessionPlan(key, "s1", split), true, func(t *testing.T, b map[string]any) {
			if countMarks(b) != 0 || b["prompt_cache_key"] != "s1" {
				t.Errorf("marks %d key %v", countMarks(b), b["prompt_cache_key"])
			}
		}},
		{"openai key context stays a string", sessionPlan(key, "s1", ctx), true, func(t *testing.T, b map[string]any) {
			if c, _ := b["messages"].([]any)[1].(map[string]any)["content"].(string); c != "CTX\n\nfirst" {
				t.Errorf("first user = %q", c)
			}
		}},
		{"implicit", sessionPlan(implicitAdapter{}, "s1", split), true, func(t *testing.T, b map[string]any) {
			if countMarks(b) != 0 || b["prompt_cache_key"] != nil {
				t.Errorf("marks %d key %v", countMarks(b), b["prompt_cache_key"])
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := testBody(c.openai)
			orig := js(b)
			before := testBody(c.openai)
			msgs := b["messages"]
			ad := newAdapter(cacheRule{Adapter: c.plan.Adapter, Reports: true})
			ad.Apply(b, c.plan)
			c.check(t, b)
			if js(msgs) != js(before["messages"]) || orig != js(before) {
				t.Error("Apply wrote into the caller's messages")
			}
			// The same plan marks the same bytes every time.
			b2 := testBody(c.openai)
			ad.Apply(b2, c.plan)
			if js(b) != js(b2) {
				t.Error("Apply is not deterministic")
			}
		})
	}
}

// Longer lifetimes must come first, and no more than 4 breakpoints.
func TestPlanNormalize(t *testing.T) {
	p := &CachePlan{Segments: []CacheSegment{
		{ID: segTools, TTL: "", Breakpoint: true},
		{ID: segSystemStatic, TTL: "1h", Breakpoint: true},
		{ID: segSystemSession, TTL: "1h", Breakpoint: true},
		{ID: segContext, TTL: "1h", Breakpoint: true},
		{ID: segTranscript, TTL: "1h", Breakpoint: true},
	}}
	normalizePlan(p)
	n := 0
	for _, s := range p.Segments {
		if s.Breakpoint {
			n++
			if s.TTL != "" {
				t.Errorf("%s: ttl %q after a 5m segment", s.ID, s.TTL)
			}
		}
	}
	if n != 4 || !p.Segments[4].Breakpoint {
		t.Errorf("breakpoints = %d (transcript kept: %v)", n, p.Segments[4].Breakpoint)
	}
}

// The plan is a function of the pinned prompt: same prompt, same plan;
// a different session part, a different plan (logged as churn).
func TestPlanHashStable(t *testing.T) {
	ad := anthropicAdapter{}
	a := sessionPlan(ad, "s1", &sessPrompt{System: "STATICone", Static: 6})
	b := sessionPlan(ad, "s1", &sessPrompt{System: "STATICone", Static: 6})
	c := sessionPlan(ad, "s1", &sessPrompt{System: "STATICtwo", Static: 6})
	if a.Hash != b.Hash || a.Hash == c.Hash {
		t.Fatalf("hashes %s %s %s", a.Hash, b.Hash, c.Hash)
	}
	if a.Segment(segSystemStatic).Hash != c.Segment(segSystemStatic).Hash {
		t.Error("static segment hash depends on the session part")
	}
	if !strings.Contains(a.String(), "tools[bp 1h] system_static[bp 1h] system_session[bp 1h] transcript_tail[bp 1h]") {
		t.Errorf("plan = %s", a)
	}
}

// openAIChildFake answers OpenAI-style requests: a tool call on the first,
// text on the next. It records headers too.
func openAIChildFake(t *testing.T, rec *recorder, hdr *[]string) *httptest.Server {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, n = rec.add(raw)
		*hdr = append(*hdr, r.Header.Get("X-Gateway"))
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"echo","arguments":"{\"s\":\"x\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":2000,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":0}}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":1920}}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func echoTool() tn.Tool {
	return tn.Tool{Name: "echo", Description: "echo s", Hints: &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{"s": map[string]any{"type": "string"}}},
		Execute: func(args map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: fmt.Sprint(args["s"])}, nil
		}}
}

// Sub-agent parity on OpenAI style: children used to go out with no
// prompt_cache_key and no provider headers. Now the same adapter keys them
// (stable over the child's loop), headers reach them, and their cache use
// is metered under the parent session.
func TestChildOpenAIParity(t *testing.T) {
	rec := &recorder{}
	var hdr []string
	srv := openAIChildFake(t, rec, &hdr)
	e := &Toolnexus{provider: Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "gpt-test", KeyValue: "fake-key",
		Headers: map[string]string{"X-Gateway": "attr"}}}
	a := agents.New("task", agents.Spec{Does: "test", Soul: subagentSoul, Tools: []tn.Tool{echoTool()}})
	res, err := a.AsTool(e.childOptions(nil)).Execute(map[string]any{"prompt": "please use a tool"}, nil)
	if err != nil || res.IsError {
		t.Fatalf("child run: %v %+v", err, res)
	}
	bodies := rec.get()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d", len(bodies))
	}
	k0, _ := bodies[0]["prompt_cache_key"].(string)
	if !strings.HasPrefix(k0, "karya-") || bodies[1]["prompt_cache_key"] != k0 {
		t.Errorf("child keys %v / %v", bodies[0]["prompt_cache_key"], bodies[1]["prompt_cache_key"])
	}
	for i, raw := range rec.raws {
		if strings.Contains(raw, "cache_control") {
			t.Errorf("child request %d: cache_control sent to a plain OpenAI-style provider", i+1)
		}
		if hdr[i] != "attr" {
			t.Errorf("child request %d: provider header missing", i+1)
		}
	}
	st := e.CacheStats("")
	if st == nil || st.Children.Requests != 2 || st.Children.CacheRead != 1920 || st.Children.Prompt != 4100 {
		t.Fatalf("child telemetry = %+v", st)
	}
}

// OpenRouter serving Claude: a child gets the explicit breakpoints with the
// 5-minute lifetime, as the parent's adapter would place them.
func TestChildOpenRouterMarks(t *testing.T) {
	old := openRouterHost
	openRouterHost = "127.0.0.1"
	t.Cleanup(func() { openRouterHost = old })
	rec := &recorder{}
	var hdr []string
	srv := openAIChildFake(t, rec, &hdr)
	e := &Toolnexus{provider: Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "anthropic/claude-test", KeyValue: "fake-key"}}
	a := agents.New("task", agents.Spec{Does: "test", Soul: subagentSoul, Tools: []tn.Tool{echoTool()}})
	if res, err := a.AsTool(e.childOptions(nil)).Execute(map[string]any{"prompt": "please use a tool"}, nil); err != nil || res.IsError {
		t.Fatalf("child run: %v %+v", err, res)
	}
	bodies := rec.get()
	for i, b := range bodies {
		msgs := b["messages"].([]any)
		if ttlOfMark(lastOf(msgs[0].(map[string]any)["content"])) != "5m" || countMarks(b) != 2+i { // the second ends with a tool result
			t.Errorf("child request %d: %s", i+1, rec.raws[i][:min(400, len(rec.raws[i]))])
		}
	}
	samePrefix(t, "child loop", bodies[0], bodies[1])
}
