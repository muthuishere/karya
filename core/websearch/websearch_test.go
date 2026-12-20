package websearch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const ddgPage = `<html><body>
<div class="result results_links result--ad"><a class="result__a" href="https://ads.example/">Ad</a></div>
<div class="result results_links"><h2><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F&amp;rut=x">Go <b>docs</b></a></h2>
<a class="result__snippet">The Go programming language documentation.</a></div>
<div class="result"><a class="result__a" href="https://blog.example.com/post">A blog</a><div class="result__snippet">Some post</div></div>
</body></html>`

func TestDuckDuckGo(t *testing.T) {
	var gotQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		gotQ = r.Form.Get("q")
		fmt.Fprint(w, ddgPage)
	}))
	defer srv.Close()
	rs, err := DuckDuckGo{BaseURL: srv.URL}.Search(context.Background(), "go docs", 10)
	if err != nil {
		t.Fatal(err)
	}
	if gotQ != "go docs" {
		t.Errorf("query sent = %q", gotQ)
	}
	if len(rs) != 2 || rs[0].URL != "https://go.dev/doc/" || rs[0].Title != "Go docs" || rs[0].Snippet == "" || rs[1].URL != "https://blog.example.com/post" {
		t.Fatalf("results: %+v", rs)
	}
}

func TestDuckDuckGoBotCheckIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	defer srv.Close()
	if _, err := (DuckDuckGo{BaseURL: srv.URL}).Search(context.Background(), "q", 5); err == nil {
		t.Fatal("202 should be an error")
	}
}

func TestRendered(t *testing.T) {
	var got string
	r := Rendered{N: "browser", Get: func(_ context.Context, u string) ([]byte, error) {
		got = u
		return []byte(ddgPage), nil
	}}
	rs, err := r.Search(context.Background(), "go docs", 1)
	if err != nil || len(rs) != 1 || rs[0].URL != "https://go.dev/doc/" || r.Name() != "browser" {
		t.Fatalf("results: %+v %v", rs, err)
	}
	if got != "https://html.duckduckgo.com/html/?q=go+docs" {
		t.Fatalf("endpoint = %q", got)
	}
	r.Get = func(context.Context, string) ([]byte, error) { return nil, errors.New("refused") }
	if _, err := r.Search(context.Background(), "q", 5); err == nil || err.Error() != "refused" {
		t.Fatalf("error not passed on: %v", err)
	}
}

func TestSearXNG(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || r.URL.Query().Get("q") != "rust" {
			http.Error(w, "bad", 400)
			return
		}
		fmt.Fprint(w, `{"results":[{"title":"Rust","url":"https://www.rust-lang.org/","content":"A language"},{"title":"x","url":""},{"title":"Docs","url":"https://doc.rust-lang.org/"}]}`)
	}))
	defer srv.Close()
	rs, err := SearXNG{BaseURL: srv.URL + "/"}.Search(context.Background(), "rust", 10)
	if err != nil || len(rs) != 2 || rs[0].Snippet != "A language" {
		t.Fatalf("%+v %v", rs, err)
	}
}

type fake struct {
	name  string
	rs    []Result
	err   error
	calls atomic.Int32
}

func (f *fake) Name() string { return f.name }
func (f *fake) Search(context.Context, string, int) ([]Result, error) {
	f.calls.Add(1)
	return f.rs, f.err
}

func TestChain(t *testing.T) {
	bad := &fake{name: "bad", err: errors.New("down")}
	empty := &fake{name: "empty"}
	good := &fake{name: "good", rs: []Result{{Title: "t", URL: "https://a.com"}}}
	rs, err := Chain{bad, empty, good}.Search(context.Background(), "q", 5)
	if err != nil || len(rs) != 1 {
		t.Fatalf("%v %v", rs, err)
	}
	if bad.calls.Load() != 2 {
		t.Errorf("failing provider should be retried once, calls=%d", bad.calls.Load())
	}
	if _, err := (Chain{bad}).Search(context.Background(), "q", 5); err == nil || !strings.Contains(err.Error(), "bad: down") {
		t.Errorf("all failed: %v", err)
	}
	if rs, err := (Chain{bad, empty}).Search(context.Background(), "q", 5); err != nil || len(rs) != 0 {
		t.Errorf("empty beats error: %v %v", rs, err)
	}
}

func TestFilterAndValidate(t *testing.T) {
	rs := []Result{{URL: "https://docs.go.dev/x"}, {URL: "https://go.dev/"}, {URL: "https://spam.com/"}, {URL: "https://notgo.dev/"}}
	if got := Filter(rs, []string{"go.dev"}, nil); len(got) != 2 {
		t.Errorf("allowed: %+v", got)
	}
	if got := Filter(rs, nil, []string{"https://spam.com"}); len(got) != 3 {
		t.Errorf("blocked: %+v", got)
	}
	msg := Request{Query: "x", Allowed: []string{"a.com"}, Blocked: []string{"b.com"}}.Validate()
	if !strings.Contains(msg, "1. query must be at least 2") || !strings.Contains(msg, "2. Cannot specify both") {
		t.Errorf("validate: %s", msg)
	}
	if (Request{Query: "ok query"}).Validate() != "" {
		t.Error("valid request refused")
	}
}

func TestBudgetRefill(t *testing.T) {
	now := time.Now()
	b := &Budget{Max: 3, PerHour: 2, now: func() time.Time { return now }}
	for i := 0; i < 3; i++ {
		if _, ok := b.Take("s"); !ok {
			t.Fatal("budget ran out early")
		}
	}
	if _, ok := b.Take("s"); ok {
		t.Fatal("budget should be spent")
	}
	if _, ok := b.Take("other"); !ok {
		t.Fatal("budgets are per session")
	}
	now = now.Add(61 * time.Minute)
	for i := 0; i < 2; i++ {
		if _, ok := b.Take("s"); !ok {
			t.Fatal("hourly refill missing")
		}
	}
	if used, ok := b.Take("s"); ok || used != 5 {
		t.Fatalf("refill should add only PerHour: used=%d ok=%v", used, ok)
	}
}

func TestConcurrencyCap(t *testing.T) {
	b := &Budget{sm: make(chan struct{}, 1)}
	rel, _ := b.Acquire(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := b.Acquire(ctx); err == nil {
		t.Fatal("second acquire should wait")
	}
	rel()
	if r, err := b.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	} else {
		r()
	}
}

func TestFormat(t *testing.T) {
	s := Format("go", []Result{{Title: "Go", URL: "https://go.dev", Snippet: "lang"}})
	if !strings.HasPrefix(s, `Web search results for query: "go"`) || !strings.Contains(s, "1. [Go](https://go.dev)") || !strings.Contains(s, "REMINDER") {
		t.Fatal(s)
	}
}

func TestDefaultChain(t *testing.T) {
	t.Setenv("KARYA_SEARXNG_URL", "http://127.0.0.1:1")
	c := Default(&fake{name: "browser"})
	if c.Name() != "searxng,duckduckgo,browser" {
		t.Fatal(c.Name())
	}
	t.Setenv("KARYA_SEARXNG_URL", "")
	if Default().Name() != "duckduckgo" {
		t.Fatal(Default().Name())
	}
}
