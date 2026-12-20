package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/browser"
	"github.com/muthuishere/karya/core/webfetch"
	"github.com/muthuishere/karya/core/websearch"
)

// fakeLLM is an OpenAI-style endpoint that answers every call with answer
// and records the last request's messages.
func fakeLLM(t *testing.T, answer string, last *[]any) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		*last, _ = body["messages"].([]any)
		b, _ := json.Marshal(answer)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%s}}]}\n\ndata: [DONE]\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWebFetchPromptPassUsesSessionModel(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	var msgs []any
	llm := fakeLLM(t, "The page says hello.", &msgs)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body><p>hello world</p></body></html>")
	}))
	defer page.Close()

	e := &Toolnexus{provider: Provider{BaseURL: "http://unused.invalid", Style: tn.StyleOpenAI, Model: "default", KeyEnv: "OPENAI_API_KEY"}}
	turnP := Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "session-model", KeyEnv: "OPENAI_API_KEY"}
	ctx := context.WithValue(context.Background(), turnKey{}, &turnInfo{session: "s1", p: turnP})
	f := webfetch.New([]webfetch.Transport{webfetch.HTTP{}}, nil, t.TempDir())
	tool := webFetchTool(f, e.webSummarizer)
	res, err := tool.Execute(map[string]any{"url": page.URL, "prompt": "what does it say?"}, &tn.ToolContext{Ctx: ctx})
	if err != nil || res.IsError || res.Output != "The page says hello." {
		t.Fatalf("%+v %v", res, err)
	}
	all, _ := json.Marshal(msgs)
	if !strings.Contains(string(all), "hello world") || !strings.Contains(string(all), "what does it say?") {
		t.Fatalf("prompt pass did not carry the page and request: %s", all)
	}
	// Same call again in the session: dedup, no second model call.
	msgs = nil
	res, _ = tool.Execute(map[string]any{"url": page.URL, "prompt": "what does it say?"}, &tn.ToolContext{Ctx: ctx})
	if !strings.HasPrefix(res.Output, "Already fetched") || msgs != nil {
		t.Fatalf("dedup: %+v", res)
	}
}

func TestWebSummarizerSkipsNonHTTPModels(t *testing.T) {
	e := &Toolnexus{provider: Provider{ACP: []string{"agent"}}}
	if e.webSummarizer(nil) != nil {
		t.Fatal("an ACP session has no one-shot model; the raw path should be used")
	}
}

func TestWebFetchPermissionKeys(t *testing.T) {
	ev := tn.BeforeToolEvent{Name: "web_fetch", Args: map[string]any{"url": "https://www.example.com/a"}}
	if grantKey(ev) != "web_fetch(domain:example.com)" {
		t.Fatal(grantKey(ev))
	}
	if webAutoAllowed(ev) {
		t.Fatal("example.com is not preapproved")
	}
	if !webAutoAllowed(tn.BeforeToolEvent{Name: "web_fetch", Args: map[string]any{"url": "https://go.dev/doc/"}}) {
		t.Fatal("go.dev should run without asking")
	}
	if grantKey(tn.BeforeToolEvent{Name: "bash"}) != "bash" {
		t.Fatal("other tools keep their name")
	}
	tool := webFetchTool(webfetch.New(nil, nil, t.TempDir()), nil)
	if !needsAsk(tool.Hints) {
		t.Fatal("web_fetch must go through the permission gate")
	}
}

func TestWebFetchAlwaysIsPerDomain(t *testing.T) {
	e := &Toolnexus{}
	asks := 0
	gate := e.permitHook("s", ModeDefault, func(r tn.Request) (tn.Answer, error) {
		asks++
		return tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}, nil
	})
	hints := &tn.ToolHints{OpenWorld: true}
	call := func(u string) {
		if ov, err := gate(context.Background(), tn.BeforeToolEvent{Name: "web_fetch", Hints: hints, Args: map[string]any{"url": u}}); err != nil || ov != nil {
			t.Fatalf("%v %v", ov, err)
		}
	}
	call("https://a.example.com/1")
	call("https://a.example.com/2")
	call("https://b.example.org/")
	call("https://pkg.go.dev/fmt")
	if asks != 2 {
		t.Fatalf("asks = %d, want 2 (one per new domain, none for docs hosts)", asks)
	}
}

// An "always" for a site covers its default port only; an "always" for a
// port covers that port only (#18).
func TestWebFetchAlwaysIsPerPort(t *testing.T) {
	e := &Toolnexus{}
	var asked []string
	gate := e.permitHook("s", ModeDefault, func(r tn.Request) (tn.Answer, error) {
		asked = append(asked, r.Data["rule"].(string))
		return tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}, nil
	})
	hints := &tn.ToolHints{OpenWorld: true}
	call := func(u string) {
		if ov, err := gate(context.Background(), tn.BeforeToolEvent{Name: "web_fetch", Hints: hints, Args: map[string]any{"url": u}}); err != nil || ov != nil {
			t.Fatalf("%v %v", ov, err)
		}
	}
	call("https://fake.example/")       // asks: example has no grant yet
	call("https://fake.example:443/x")  // default port: covered
	call("http://fake.example:80/")     // upgraded to https on port 80: asks
	call("https://fake.example:8080/")  // another port: asks
	call("https://fake.example:8080/y") // covered by the :8080 grant
	call("https://other.example:9090/") // asks
	call("https://other.example/")      // no port: the :9090 grant does not cover it
	want := "web_fetch(domain:fake.example),web_fetch(domain:fake.example:80),web_fetch(domain:fake.example:8080),web_fetch(domain:other.example:9090),web_fetch(domain:other.example)"
	if got := strings.Join(asked, ","); got != want {
		t.Fatalf("asked for %s\nwant %s", got, want)
	}
}

func TestWebSearchTool(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{"title":"Go","url":"https://go.dev/","content":"lang"},{"title":"Spam","url":"https://spam.example/","content":"x"}]}`)
	}))
	defer srv.Close()
	b := &websearch.Budget{Max: 1, PerHour: 1}
	tool := webSearchTool(websearch.SearXNG{BaseURL: srv.URL}, b)
	ctx := &tn.ToolContext{Ctx: context.WithValue(context.Background(), turnKey{}, &turnInfo{session: "s"})}
	res, _ := tool.Execute(map[string]any{"query": "golang", "blocked_domains": []any{"spam.example"}}, ctx)
	if res.IsError || !strings.Contains(res.Output, "[Go](https://go.dev/)") || strings.Contains(res.Output, "Spam") {
		t.Fatalf("%+v", res)
	}
	res, _ = tool.Execute(map[string]any{"query": "golang"}, ctx)
	if res.IsError || !strings.Contains(res.Output, "budget") {
		t.Fatalf("budget exhaustion should be a soft result: %+v", res)
	}
	res, _ = tool.Execute(map[string]any{"query": "golang", "allowed_domains": []any{"a"}, "blocked_domains": []any{"b"}}, ctx)
	if !res.IsError || !strings.Contains(res.Output, "Cannot specify both") {
		t.Fatalf("%+v", res)
	}
	res, _ = tool.Execute(map[string]any{}, nil)
	if !res.IsError {
		t.Fatal("empty args should be refused")
	}
}

func TestWebToolsSwitches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KARYA_WEB", "off")
	if newWebTools(nil).tools(nil) != nil {
		t.Fatal("KARYA_WEB=off should drop the web tools")
	}
	t.Setenv("KARYA_WEB", "")
	t.Setenv("KARYA_DISABLE_WEB_FETCH", "1")
	ts := newWebTools(nil).tools(nil)
	if len(ts) != 1 || ts[0].Name != "web_search" {
		t.Fatalf("got %d tools", len(ts))
	}
	t.Setenv("KARYA_DISABLE_WEB_FETCH", "")
	t.Setenv("KARYA_DISABLE_WEB_SEARCH", "1")
	ts = newWebTools(nil).tools(nil)
	if len(ts) != 1 || ts[0].Name != "web_fetch" {
		t.Fatalf("got %d tools", len(ts))
	}
}

// The real wiring wraps every browser transport (#24): none runs for a host
// off the allowlist, and plain HTTP comes last.
func TestFetchTransportsGateTheBrowsers(t *testing.T) {
	pw := &webfetch.Playwright{Bin: "/nonexistent/fake-playwright-cli"}
	ts := fetchTransports(pw, &browser.Browser{})
	if len(ts) != 3 {
		t.Fatalf("got %d transports", len(ts))
	}
	if _, ok := ts[len(ts)-1].(webfetch.HTTP); !ok {
		t.Fatalf("last transport is %s, want http", ts[len(ts)-1].Name())
	}
	u, _ := url.Parse("https://example.test/page")
	for _, tr := range ts[:len(ts)-1] {
		if _, err := tr.Fetch(context.Background(), u); !errors.Is(err, webfetch.ErrNotAllowlisted) {
			t.Fatalf("%s ran for a host off the allowlist: %v", tr.Name(), err)
		}
	}
}
