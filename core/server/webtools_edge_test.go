package server

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/webfetch"
	"github.com/muthuishere/karya/core/websearch"
)

// wtProvider is a websearch.Provider that records what it was asked.
type wtProvider struct {
	calls atomic.Int32
	n     atomic.Int32
	q     atomic.Value
	rs    []websearch.Result
	err   error
}

func (p *wtProvider) Name() string { return "wt" }
func (p *wtProvider) Search(_ context.Context, q string, n int) ([]websearch.Result, error) {
	p.calls.Add(1)
	p.n.Store(int32(n))
	p.q.Store(q)
	return p.rs, p.err
}

func wtCtx(session string) *tn.ToolContext {
	return &tn.ToolContext{Ctx: context.WithValue(context.Background(), turnKey{}, &turnInfo{session: session})}
}

func TestWebSearchSoftRefusalNeverCallsProvider(t *testing.T) {
	p := &wtProvider{rs: []websearch.Result{{Title: "a", URL: "https://a.example/"}}}
	tool := webSearchTool(p, &websearch.Budget{Max: 1, PerHour: 1})
	ctx := wtCtx("s")
	if res, _ := tool.Execute(map[string]any{"query": "first"}, ctx); res.IsError {
		t.Fatalf("first: %+v", res)
	}
	res, err := tool.Execute(map[string]any{"query": "second"}, ctx)
	if err != nil || res.IsError || res.Output != websearch.Exhausted {
		t.Fatalf("exhausted: %+v %v", res, err)
	}
	if p.calls.Load() != 1 {
		t.Fatalf("provider called %d times; an exhausted budget must not search", p.calls.Load())
	}
	// Another session has its own budget.
	if res, _ := tool.Execute(map[string]any{"query": "third"}, wtCtx("other")); res.IsError || res.Output == websearch.Exhausted {
		t.Fatalf("other session: %+v", res)
	}
}

func TestWebSearchInvalidRequestsSpendNoBudget(t *testing.T) {
	p := &wtProvider{}
	b := &websearch.Budget{Max: 1, PerHour: 1}
	tool := webSearchTool(p, b)
	for _, args := range []map[string]any{
		{}, {"query": ""}, {"query": "x"}, {"query": 42},
		{"query": "ok", "allowed_domains": "a.com", "blocked_domains": []any{"b.com"}},
	} {
		if res, _ := tool.Execute(args, wtCtx("s")); !res.IsError {
			t.Errorf("%v accepted: %+v", args, res)
		}
	}
	if p.calls.Load() != 0 {
		t.Fatal("an invalid request reached the provider")
	}
	if _, ok := b.Take("s"); !ok {
		t.Fatal("invalid requests spent the budget")
	}
}

func TestWebSearchMaxAndOverAsk(t *testing.T) {
	var rs []websearch.Result
	for i := 0; i < 40; i++ {
		rs = append(rs, websearch.Result{Title: "r", URL: "https://r" + string(rune('a'+i%26)) + ".example/"})
	}
	p := &wtProvider{rs: rs}
	tool := webSearchTool(p, &websearch.Budget{Max: 100, PerHour: 1})
	for _, c := range []struct {
		args          map[string]any
		wantAsk       int32
		wantStructLen int
	}{
		{map[string]any{"query": "qq"}, 8, 8},
		{map[string]any{"query": "qq", "max": float64(3)}, 3, 3},
		{map[string]any{"query": "qq", "max": float64(500)}, 25, 25},
		{map[string]any{"query": "qq", "max": float64(-2)}, 8, 8},
		{map[string]any{"query": "qq", "max": "7"}, 8, 8},
		{map[string]any{"query": "qq", "max": float64(5), "blocked_domains": []any{"nothing.example"}}, 30, 5},
		{map[string]any{"query": "qq", "max": float64(20), "allowed_domains": "ra.example, rb.example"}, 60, 4},
	} {
		res, _ := tool.Execute(c.args, wtCtx("s"))
		got, _ := res.Structured.([]websearch.Result)
		if res.IsError || p.n.Load() != c.wantAsk || len(got) != c.wantStructLen {
			t.Errorf("%v: asked %d (want %d), got %d results (want %d): %s", c.args, p.n.Load(), c.wantAsk, len(got), c.wantStructLen, res.Output)
		}
	}
	if res, _ := tool.Execute(map[string]any{"query": "  padded  "}, wtCtx("s")); p.q.Load() != "padded" || res.Metadata["web_search_requests"] != 1 {
		t.Fatalf("query not trimmed: %q %+v", p.q.Load(), res.Metadata)
	}
}

func TestWebSearchProviderErrorIsToolError(t *testing.T) {
	p := &wtProvider{err: errors.New("all backends down")}
	res, _ := webSearchTool(p, &websearch.Budget{Max: 5, PerHour: 1}).Execute(map[string]any{"query": "qq"}, nil)
	if !res.IsError || !strings.Contains(res.Output, "all backends down") {
		t.Fatalf("%+v", res)
	}
}

func TestWebSearchCancelledWhileWaitingForSlot(t *testing.T) {
	t.Setenv("KARYA_WEB_SEARCH_CONCURRENCY", "1")
	b := websearch.NewBudget()
	rel, err := b.Acquire(context.Background()) // the only slot
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &wtProvider{}
	res, _ := webSearchTool(p, b).Execute(map[string]any{"query": "qq"}, &tn.ToolContext{Ctx: ctx})
	if !res.IsError || !strings.Contains(res.Output, "cancelled") || p.calls.Load() != 0 {
		t.Fatalf("%+v calls=%d", res, p.calls.Load())
	}
}

func TestStrList(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{nil, ""},
		{[]any{"a", " ", 3, "b"}, "a|b"},
		{[]string{"x", "y"}, "x|y"},
		{"a, b ,,c", "a|b|c"},
		{"", ""},
		{42, ""},
	} {
		if got := strings.Join(strList(c.in), "|"); got != c.want {
			t.Errorf("strList(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWebFetchToolArgs(t *testing.T) {
	var gotURL string
	tr := webfetch.Func{N: "fake", F: func(ctx context.Context, u *url.URL) (*webfetch.Page, error) {
		gotURL = u.String()
		return &webfetch.Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte(strings.Repeat("y", 100))}, nil
	}}
	f := webfetch.New([]webfetch.Transport{tr}, nil, t.TempDir())
	f.RawBudget = 10
	tool := webFetchTool(f, nil)
	for _, args := range []map[string]any{{}, {"url": "   "}, {"url": 7}} {
		if res, _ := tool.Execute(args, nil); !res.IsError || !strings.Contains(res.Output, "needs a url") {
			t.Errorf("%v: %+v", args, res)
		}
	}
	res, _ := tool.Execute(map[string]any{"url": "http://example.com/p", "offset": float64(90)}, wtCtx("s"))
	if res.IsError || gotURL != "https://example.com/p" || !strings.Contains(res.Output, "offset=90 total=100") {
		t.Fatalf("got %q %+v", gotURL, res)
	}
	if out, ok := res.Structured.(webfetch.Output); !ok || out.Via != "fake" {
		t.Fatalf("structured: %#v", res.Structured)
	}
	res, _ = tool.Execute(map[string]any{"url": "ftp://example.com/"}, nil)
	if !res.IsError || !strings.Contains(res.Output, "web-fetch-scheme") {
		t.Fatalf("bad scheme: %+v", res)
	}
	// The per-call summarizer from the session is used for a prompt.
	sumTool := webFetchTool(f, func(*tn.ToolContext) webfetch.Summarizer {
		return func(context.Context, string, string) (string, error) { return "from session model", nil }
	})
	res, _ = sumTool.Execute(map[string]any{"url": "https://example.com/q", "prompt": "what?"}, wtCtx("s2"))
	if res.Output != "from session model" {
		t.Fatalf("summarizer: %+v", res)
	}
}

func TestGrantKeyEdgeCases(t *testing.T) {
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"url": "https://WWW.Example.com:8443/x"}, "web_fetch(domain:example.com:8443)"},
		{map[string]any{"url": "https://a.b.example/"}, "web_fetch(domain:a.b.example)"},
		{map[string]any{"url": "not a url"}, "web_fetch"},
		{map[string]any{}, "web_fetch"},
	} {
		if got := grantKey(tn.BeforeToolEvent{Name: "web_fetch", Args: c.args}); got != c.want {
			t.Errorf("grantKey(%v) = %q, want %q", c.args, got, c.want)
		}
	}
	if webAutoAllowed(tn.BeforeToolEvent{Name: "web_search", Args: map[string]any{"url": "https://go.dev/"}}) {
		t.Error("only web_fetch is auto-allowed for docs hosts")
	}
	if webAutoAllowed(tn.BeforeToolEvent{Name: "web_fetch", Args: map[string]any{"url": "https://github.com/muthuishere/../evil"}}) {
		t.Error("a dot-segment path escaped the docs allowlist")
	}
}

// An "always" given for a garbage URL (key "web_fetch") must not open every
// domain: real URLs use per-domain keys.
func TestWebFetchAlwaysOnBadURLDoesNotAllowAll(t *testing.T) {
	e := &Toolnexus{}
	asks := 0
	gate := e.permitHook("s", ModeDefault, func(r tn.Request) (tn.Answer, error) {
		asks++
		return tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}, nil
	})
	hints := &tn.ToolHints{OpenWorld: true}
	for _, u := range []string{"garbage", "https://real.example/"} {
		if _, err := gate(context.Background(), tn.BeforeToolEvent{Name: "web_fetch", Hints: hints, Args: map[string]any{"url": u}}); err != nil {
			t.Fatal(err)
		}
	}
	if asks != 2 {
		t.Fatalf("asks = %d, want 2", asks)
	}
}

func TestWebCtxAndCallSession(t *testing.T) {
	ctx, cancel := webCtx(nil, 0)
	defer cancel()
	if ctx.Err() == nil {
		<-ctx.Done()
	}
	if callSession(nil) != "" || callSession(&tn.ToolContext{}) != "" || callSession(&tn.ToolContext{Ctx: context.Background()}) != "" {
		t.Fatal("no turn info means no session")
	}
	if callSession(wtCtx("abc")) != "abc" {
		t.Fatal("session from the turn")
	}
}
