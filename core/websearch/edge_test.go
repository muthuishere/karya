package websearch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func ddgParse(t *testing.T, src string) []Result {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return parseDDG(doc)
}

func TestParseDDGOddHTML(t *testing.T) {
	cases := []struct {
		name string
		html string
		want []Result
	}{
		{"empty page", ``, nil},
		{"challenge page", `<html><body><form id="challenge-form">Unfortunately, bots use DuckDuckGo too.</form></body></html>`, nil},
		{"result without link is skipped",
			`<div class="result"><div class="result__snippet">orphan snippet</div></div>`, nil},
		{"link without title text is skipped",
			`<div class="result"><a class="result__a" href="https://x.example/"></a></div>`, nil},
		{"ad skipped even with other classes",
			`<div class="result result--ad results_links_deep"><a class="result__a" href="https://ad.example/">Ad</a></div>`, nil},
		{"result--ad-like class names are not ads",
			`<div class="result result--adx"><a class="result__a" href="https://ok.example/">Ok</a></div>`,
			[]Result{{Title: "Ok", URL: "https://ok.example/"}}},
		{"similar class names are not results",
			`<div class="results"><div class="result__body"><a class="result__a" href="https://in.example/">In</a></div></div>`, nil},
		{"whitespace and entities in title and snippet",
			`<div class="result"><a class="result__a" href="https://e.example/">  Tom &amp;
			Jerry   </a><a class="result__snippet">  a   <b>b</b>
			c </a></div>`,
			[]Result{{Title: "Tom & Jerry", URL: "https://e.example/", Snippet: "a b c"}}},
		{"unclosed tags",
			`<div class="result"><a class="result__a" href="https://u.example/">Unclosed<div class="result"><a class="result__a" href="https://v.example/">Second`,
			[]Result{{Title: "Unclosed", URL: "https://u.example/"}}},
		{"redirect link with no uddg stays as is",
			`<div class="result"><a class="result__a" href="https://duckduckgo.com/y.js?ad_provider=x">Y</a></div>`,
			[]Result{{Title: "Y", URL: "https://duckduckgo.com/y.js?ad_provider=x"}}},
	}
	for _, c := range cases {
		got := ddgParse(t, c.html)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestUnwrapDDG(t *testing.T) {
	for in, want := range map[string]string{
		"//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&rut=1":             "https://go.dev/",
		"https://duckduckgo.com/l/?uddg=https%3A%2F%2Fa.example%2Fb%3Fc%3Dd": "https://a.example/b?c=d",
		"https://html.duckduckgo.com/l/?uddg=https%3A%2F%2Fh.example":        "https://h.example",
		"/l/?uddg=https%3A%2F%2Frel.example%2Fx&rut=2":                       "https://rel.example/x",
		"https://plain.example/":                                             "https://plain.example/",
		"https://other.example/l/?uddg=https%3A%2F%2Fevil.example":           "https://other.example/l/?uddg=https%3A%2F%2Fevil.example",
		"":         "",
		"%zz-bad":  "%zz-bad",
		"//dangle": "https://dangle",
	} {
		if got := UnwrapDDG(in); got != want {
			t.Errorf("UnwrapDDG(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDuckDuckGoLimitsAndHeaders(t *testing.T) {
	var ua, ct, method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua, ct, method = r.UserAgent(), r.Header.Get("Content-Type"), r.Method
		var b strings.Builder
		for i := 0; i < 15; i++ {
			fmt.Fprintf(&b, `<div class="result"><a class="result__a" href="https://r%d.example/">R%d</a></div>`, i, i)
		}
		fmt.Fprint(w, b.String())
	}))
	defer srv.Close()
	rs, err := DuckDuckGo{BaseURL: srv.URL}.Search(context.Background(), "q & a=b", 4)
	if err != nil || len(rs) != 4 || rs[3].URL != "https://r3.example/" {
		t.Fatalf("%+v %v", rs, err)
	}
	if method != http.MethodPost || ct != "application/x-www-form-urlencoded" || !strings.Contains(ua, "Mozilla") {
		t.Fatalf("method=%s ct=%s ua=%s", method, ct, ua)
	}
	rs, _ = DuckDuckGo{BaseURL: srv.URL}.Search(context.Background(), "q", 0)
	if len(rs) != 15 {
		t.Fatalf("n=0 means no cap: %d", len(rs))
	}
}

func TestDuckDuckGoErrors(t *testing.T) {
	for _, st := range []int{http.StatusAccepted, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(st) }))
		_, err := DuckDuckGo{BaseURL: srv.URL}.Search(context.Background(), "q", 5)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(st)) {
			t.Errorf("status %d: %v", st, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close() // connection refused
	if _, err := (DuckDuckGo{BaseURL: srv.URL}).Search(context.Background(), "q", 5); err == nil {
		t.Error("a dead server must be an error")
	}
	if _, err := (DuckDuckGo{BaseURL: "://bad"}).Search(context.Background(), "q", 5); err == nil {
		t.Error("a bad base URL must be an error")
	}
}

func TestSearXNGOddJSON(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		n       int
		wantN   int
		wantErr bool
	}{
		{"no results key", 200, `{}`, 5, 0, false},
		{"null results", 200, `{"results":null}`, 5, 0, false},
		{"html instead of json", 200, `<html>format not allowed</html>`, 5, 0, true},
		{"truncated json", 200, `{"results":[{"title":"a","url":"https://a`, 5, 0, true},
		{"wrong types", 200, `{"results":"nope"}`, 5, 0, true},
		{"format disabled 403", 403, `forbidden`, 5, 0, true},
		{"cap n", 200, `{"results":[{"url":"https://1.e"},{"url":"https://2.e"},{"url":"https://3.e"}]}`, 2, 2, false},
		{"extra fields ignored", 200, `{"query":"x","results":[{"url":"https://1.e","engine":"g","score":1.5}]}`, 5, 1, false},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
		}))
		rs, err := SearXNG{BaseURL: srv.URL}.Search(context.Background(), "x", c.n)
		srv.Close()
		if (err != nil) != c.wantErr || len(rs) != c.wantN {
			t.Errorf("%s: %d results, err=%v", c.name, len(rs), err)
		}
	}
}

func TestSearXNGTrimsAndEncodesQuery(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		fmt.Fprint(w, `{"results":[{"title":"  T  ","url":"https://t.e","content":"  c  "}]}`)
	}))
	defer srv.Close()
	rs, err := SearXNG{BaseURL: srv.URL + "///"}.Search(context.Background(), "a&b=c #d", 5)
	if err != nil || q != "a&b=c #d" || rs[0].Title != "T" || rs[0].Snippet != "c" {
		t.Fatalf("q=%q rs=%+v err=%v", q, rs, err)
	}
}

func TestChainRetriesOnceThenMovesOn(t *testing.T) {
	var calls atomic.Int32
	flaky := provFunc{"flaky", func() ([]Result, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("blip")
		}
		return []Result{{Title: "ok", URL: "https://ok.e"}}, nil
	}}
	rs, err := Chain{flaky}.Search(context.Background(), "q", 5)
	if err != nil || len(rs) != 1 || calls.Load() != 2 {
		t.Fatalf("retry: calls=%d rs=%v err=%v", calls.Load(), rs, err)
	}
	var down atomic.Int32
	dead := provFunc{"dead", func() ([]Result, error) { down.Add(1); return nil, errors.New("dead") }}
	_, err = Chain{dead, dead}.Search(context.Background(), "q", 5)
	if err == nil || down.Load() != 4 || !strings.Contains(err.Error(), "dead: dead") {
		t.Fatalf("all down: calls=%d err=%v", down.Load(), err)
	}
	if rs, err := (Chain{}).Search(context.Background(), "q", 5); rs != nil || err != nil {
		t.Fatalf("empty chain: %v %v", rs, err)
	}
	// Empty from one, error from the other: no results, not an error.
	empty := provFunc{"empty", func() ([]Result, error) { return nil, nil }}
	if rs, err := (Chain{dead, empty}).Search(context.Background(), "q", 5); rs != nil || err != nil {
		t.Fatalf("empty+dead: %v %v", rs, err)
	}
}

func TestChainCancelledSkipsRetryWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	p := provFunc{"p", func() ([]Result, error) { calls.Add(1); cancel(); return nil, errors.New("x") }}
	start := time.Now()
	Chain{p}.Search(ctx, "q", 5)
	if calls.Load() != 1 || time.Since(start) > 250*time.Millisecond {
		t.Fatalf("a cancelled search retried: calls=%d after %v", calls.Load(), time.Since(start))
	}
}

type provFunc struct {
	n string
	f func() ([]Result, error)
}

func (p provFunc) Name() string { return p.n }
func (p provFunc) Search(context.Context, string, int) ([]Result, error) {
	return p.f()
}

func TestFilterEdgeCases(t *testing.T) {
	rs := []Result{
		{URL: "https://Example.COM/a"},
		{URL: "https://sub.example.com/b"},
		{URL: "https://notexample.com/c"},
		{URL: "https://example.com.evil.net/d"},
		{URL: "not a url %zz"},
		{URL: "https://other.org:8443/e"},
	}
	urls := func(rs []Result) string {
		var s []string
		for _, r := range rs {
			s = append(s, r.URL)
		}
		return strings.Join(s, " ")
	}
	cases := []struct {
		allowed, blocked []string
		want             string
	}{
		{[]string{"example.com"}, nil, "https://Example.COM/a https://sub.example.com/b"},
		{[]string{"*.example.com"}, nil, "https://Example.COM/a https://sub.example.com/b"},
		{[]string{"https://EXAMPLE.com/"}, nil, "https://Example.COM/a https://sub.example.com/b"},
		{[]string{" other.org "}, nil, "https://other.org:8443/e"},
		{[]string{"", "  "}, nil, ""},
		{nil, []string{"example.com"}, "https://notexample.com/c https://example.com.evil.net/d not a url %zz https://other.org:8443/e"},
		{nil, []string{"com"}, "https://example.com.evil.net/d not a url %zz https://other.org:8443/e"},
		{nil, nil, urls(rs)},
	}
	for _, c := range cases {
		got := urls(Filter(rs, c.allowed, c.blocked))
		if got != c.want {
			t.Errorf("Filter(allowed=%q, blocked=%q) = %q, want %q", c.allowed, c.blocked, got, c.want)
		}
	}
	// Filter must not modify its input.
	in := []Result{{URL: "https://a.e"}, {URL: "https://b.e"}}
	Filter(in, nil, []string{"a.e"})
	if in[0].URL != "https://a.e" || in[1].URL != "https://b.e" {
		t.Fatalf("input changed: %+v", in)
	}
}

func TestValidateNumbersProblems(t *testing.T) {
	for _, c := range []struct {
		r    Request
		want []string
	}{
		{Request{Query: "go"}, nil},
		{Request{Query: "日本"}, nil}, // two runes, six bytes
		{Request{Query: "  "}, []string{"1. query is required"}},
		{Request{Query: " x "}, []string{"1. query must be at least 2 characters"}},
		{Request{Query: "", Allowed: []string{"a"}, Blocked: []string{"b"}}, []string{"1. query is required", "2. Cannot specify both"}},
	} {
		got := c.r.Validate()
		if (got == "") != (c.want == nil) {
			t.Errorf("%+v: %q", c.r, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%+v: %q lacks %q", c.r, got, w)
			}
		}
	}
}

func TestFormatEdgeCases(t *testing.T) {
	s := Format(`q "quoted"`, nil)
	if !strings.Contains(s, `"q \"quoted\""`) || !strings.Contains(s, "No results.") || strings.Contains(s, "REMINDER") {
		t.Fatalf("empty: %s", s)
	}
	s = Format("q", []Result{{Title: "No snippet", URL: "https://n.e"}, {Title: "Two", URL: "https://t.e", Snippet: "s"}})
	if strings.Contains(s, "1. [No snippet](https://n.e)\n   \n") || !strings.Contains(s, "2. [Two](https://t.e)\n   s\n") {
		t.Fatalf("format: %s", s)
	}
}

func TestBudgetRefillEdgeCases(t *testing.T) {
	now := time.Now()
	b := &Budget{Max: 2, PerHour: 5, now: func() time.Time { return now }}
	b.Take("s")
	b.Take("s")
	// 59 minutes: nothing yet.
	now = now.Add(59 * time.Minute)
	if _, ok := b.Take("s"); ok {
		t.Fatal("refilled before the hour")
	}
	// Past the hour: refill is capped at Max, not Max+PerHour.
	now = now.Add(2 * time.Minute)
	for i := 0; i < 2; i++ {
		if _, ok := b.Take("s"); !ok {
			t.Fatalf("take %d after refill", i)
		}
	}
	if _, ok := b.Take("s"); ok {
		t.Fatal("refill exceeded Max")
	}
	// Partial hours carry over: 1h59 after the last refill point gives one
	// refill now and the next one minute later.
	now = now.Add(118 * time.Minute) // 1h59 after the refill point
	b.Take("s")
	b.Take("s")
	if _, ok := b.Take("s"); ok {
		t.Fatal("over budget")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := b.Take("s"); !ok {
		t.Fatal("the leftover 59 minutes were lost: refill clock reset on each refill")
	}
	// A long idle refills fully, no overflow.
	now = now.Add(1000 * time.Hour)
	n := 0
	for {
		if _, ok := b.Take("s"); !ok {
			break
		}
		n++
	}
	if n != 2 {
		t.Fatalf("after a long idle %d searches, want %d", n, 2)
	}
}

func TestBudgetZeroMaxAndConcurrentTakes(t *testing.T) {
	b := &Budget{Max: 0, PerHour: 1}
	if _, ok := b.Take("s"); ok {
		t.Fatal("Max 0 allowed a search")
	}
	b = &Budget{Max: 100, PerHour: 1}
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, k := b.Take("s"); k {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 100 {
		t.Fatalf("%d takes succeeded, want 100", ok.Load())
	}
	var nilSem Budget
	rel, err := nilSem.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rel()
}

func TestNewBudgetEnv(t *testing.T) {
	t.Setenv("KARYA_WEB_SEARCH_MAX", "3")
	t.Setenv("KARYA_WEB_SEARCH_PER_HOUR", "-1")
	t.Setenv("KARYA_WEB_SEARCH_CONCURRENCY", "x")
	b := NewBudget()
	if b.Max != 3 || b.PerHour != 100 || cap(b.sm) != 4 {
		t.Fatalf("max=%d perHour=%d conc=%d", b.Max, b.PerHour, cap(b.sm))
	}
	t.Setenv("KARYA_WEB_SEARCH_MAX", "0")
	if NewBudget().Max != 200 {
		t.Fatal("0 should fall back to the default")
	}
}

func TestDefaultChainTrimsSearXNG(t *testing.T) {
	t.Setenv("KARYA_SEARXNG_URL", "   ")
	if Default().Name() != "duckduckgo" {
		t.Fatal("blank KARYA_SEARXNG_URL must not add searxng")
	}
}
