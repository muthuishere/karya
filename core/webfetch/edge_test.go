package webfetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// --- URL validation -------------------------------------------------------

func TestValidateEdgeCases(t *testing.T) {
	ok := func(want string) string { return "ok:" + want }
	cases := []struct {
		in   string
		want string // "ok:<normalised>" or an error code prefix
	}{
		{"  https://example.com/x  ", ok("https://example.com/x")},
		{"HTTPS://Example.com/A", ok("https://Example.com/A")},
		{"HtTp://example.com", ok("https://example.com")},
		{"http://[::1]:8080/a", ok("http://[::1]:8080/a")},
		{"http://127.0.0.2/", ok("http://127.0.0.2/")}, // all of 127/8 is loopback
		{"https://127.0.0.1/", ok("https://127.0.0.1/")},
		{"http://10.0.0.1/", ok("https://10.0.0.1/")}, // not loopback: upgraded
		{"https://example.com./", ok("https://example.com./")},
		{"https://xn--bcher-kva.example/", ok("https://xn--bcher-kva.example/")},
		{"https://example.com/a?b=c#d", ok("https://example.com/a?b=c")},
		{"https://user@example.com/", "web-fetch-credentials"},
		{"https://:pw@example.com/", "web-fetch-credentials"},
		{"http://localhost:3000/", "web-fetch-dotless-host"},
		{"https://./", "web-fetch-dotless-host"},
		{"javascript:alert(1)", "web-fetch-bad-url"},
		{"file:///etc/passwd", "web-fetch-bad-url"},
		{"//example.com/x", "web-fetch-scheme"},
		{"ws://example.com/", "web-fetch-scheme"},
		{"gopher://example.com/", "web-fetch-scheme"},
		{"https:///path-only", "web-fetch-bad-url"},
		{"", "web-fetch-bad-url"},
		{"https://exa mple.com/", "web-fetch-bad-url"},
		{"https://example.com/%zz", "web-fetch-bad-url"},
	}
	for _, c := range cases {
		u, err := Validate(c.in)
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = "ok:" + u.String()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("Validate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestValidateLengthBoundary(t *testing.T) {
	base := "https://example.com/"
	exact := base + strings.Repeat("a", MaxURL-len(base))
	if _, err := Validate(exact); err != nil {
		t.Fatalf("a URL of exactly %d characters must pass: %v", MaxURL, err)
	}
	if _, err := Validate(exact + "a"); !errors.Is(err, ErrURLTooLong) {
		t.Fatalf("one over the limit: %v", err)
	}
	// Surrounding whitespace does not count toward the limit.
	if _, err := Validate("   " + exact + "   "); err != nil {
		t.Fatalf("trimmed URL of the limit: %v", err)
	}
}

func TestDomainEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.example.com/x": "example.com",
		"https://WWW.EXAMPLE.COM":   "example.com",
		"https://sub.www.example":   "sub.www.example",
		"https://example.com:8443/": "example.com:8443",
		"https://example.com:443/":  "example.com",
		"http://example.com/":       "example.com",    // upgraded: https on 443
		"http://example.com:80/":    "example.com:80", // upgraded: https, but on port 80
		"http://example.com:443/":   "example.com",    // upgraded: https on 443
		"http://127.0.0.1/":         "127.0.0.1:80",   // loopback keeps http on 80
		"https://127.0.0.1/":        "127.0.0.1",      // a different port: a different key
		"https://user@example.com/": "example.com",    // not fetchable, still keyed
		"  https://a.b.c/  ":        "a.b.c",
		"https://[::1]:80/":         "[::1]:80",
		"https://[::1]/":            "::1",
		"not a url %zz":             "",
	} {
		if got := Domain(map[string]any{"url": in}); got != want {
			t.Errorf("Domain(%q) = %q, want %q", in, got, want)
		}
	}
	if Domain(map[string]any{}) != "" || Domain(map[string]any{"url": 42}) != "" {
		t.Error("missing or non-string url must give an empty domain")
	}
}

func TestPreapprovedEdgeCases(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://go.dev/doc", true},
		{"https://GO.DEV/doc", true},
		{"http://go.dev/doc", true}, // upgraded first
		{"https://go.dev.evil.example/", false},
		{"https://evilgo.dev/", false},
		{"https://sub.go.dev/", false}, // exact hosts only
		{"https://github.com/muthuishere", true},
		{"https://github.com/muthuishere/karya", true},
		{"https://github.com/muthuishereX/karya", false},
		{"https://github.com/golang/go/wiki/Modules", true},
		// Dot segments must not walk out of an allowed prefix: servers
		// normalise them, so this would read github.com/evil/x unasked.
		{"https://github.com/muthuishere/../evil/x", false},
		{"https://github.com/muthuishere/%2e%2e/evil/x", false},
		{"https://github.com/muthuishere/%2E%2E/evil/x", false},
		{"https://github.com/muthuishere/./x", false},
		{"https://github.com/golang/go/wiki/../../../evil", false},
	}
	for _, c := range cases {
		if got := PreapprovedArgs(map[string]any{"url": c.url}); got != c.want {
			t.Errorf("PreapprovedArgs(%q) = %v, want %v", c.url, got, c.want)
		}
	}
	if Preapproved(nil) {
		t.Error("nil URL preapproved")
	}
	if Preapproved(&url.URL{Scheme: "http", Host: "go.dev"}) {
		t.Error("plain http must not be preapproved")
	}
}

// --- HTML to markdown -----------------------------------------------------

func TestToMarkdownEdgeCases(t *testing.T) {
	base, _ := url.Parse("https://ex.com/dir/page")
	cases := []struct {
		name    string
		html    string
		want    []string
		notWant []string
	}{
		{"hidden and skipped tags",
			`<body><p>shown</p><div hidden>h1</div><span aria-hidden="true">h2</span><noscript>ns</noscript><iframe>ifr</iframe><template>tpl</template><svg><text>svgtext</text></svg><canvas>cv</canvas></body>`,
			[]string{"shown"}, []string{"h1", "h2", "ns", "ifr", "tpl", "svgtext", "cv"}},
		{"javascript links any case",
			`<a href="JavaScript:alert(1)">a</a> <a href=" javascript:x">b</a>`,
			[]string{"a", "b"}, []string{"alert", "javascript:", "JavaScript:", "]("}},
		{"data images any case",
			`<img src="DATA:image/png;base64,AAAA" alt="pic"><img src="data:x" alt="p2">`,
			nil, []string{"AAAA", "DATA:", "data:"}},
		{"empty alt is not the word alt",
			`<img src="/i.png" alt="">`,
			[]string{"![](https://ex.com/i.png)"}, []string{"![alt]"}},
		{"empty href is not a link to /href",
			`<a href="">text</a>`,
			[]string{"text"}, []string{"/href", "]("}},
		{"relative links resolved",
			`<a href="../up">u</a> <a href="#frag">f</a> <a href="//cdn.ex/x">c</a>`,
			[]string{"[u](https://ex.com/up)", "[f](https://ex.com/dir/page#frag)", "[c](https://cdn.ex/x)"}, nil},
		{"ordered and nested lists",
			`<ol><li>one</li><li>two<ul><li>inner</li></ul></li></ol>`,
			[]string{"1. one", "2. two", "  - inner"}, nil},
		{"table pipes escaped and ragged rows padded",
			`<table><tr><th>a|b</th><th>c</th></tr><tr><td>1</td></tr></table>`,
			[]string{`| a\|b | c |`, "| --- | --- |", "| 1 |  |"}, nil},
		{"blockquote",
			`<blockquote><p>quoted</p></blockquote>`,
			[]string{"> quoted"}, nil},
		{"malformed html still yields text",
			`<p>open <b>bold <i>both</p> tail <div><span>unclosed`,
			[]string{"open", "bold", "both", "tail", "unclosed"}, nil},
		{"br and hr",
			`<p>a<br>b</p><hr><p>c</p>`,
			[]string{"a  \nb", "---", "c"}, nil},
		{"inline code and pre",
			`<p>use <code>go test</code></p><pre>line1
line2</pre>`,
			[]string{"`go test`", "```\nline1\nline2\n```"}, nil},
	}
	for _, c := range cases {
		md, _ := ToMarkdown([]byte(c.html), base)
		for _, w := range c.want {
			if !strings.Contains(md, w) {
				t.Errorf("%s: markdown lacks %q:\n%s", c.name, w, md)
			}
		}
		for _, nw := range c.notWant {
			if strings.Contains(md, nw) {
				t.Errorf("%s: markdown has %q:\n%s", c.name, nw, md)
			}
		}
	}
}

func TestToMarkdownNilBaseAndTitle(t *testing.T) {
	md, title := ToMarkdown([]byte(`<html><head><title>  Spaced  Title </title><script>evil()</script></head><body><a href="/x">l</a></body></html>`), nil)
	if title != "Spaced  Title" {
		t.Errorf("title = %q", title)
	}
	if !strings.Contains(md, "[l](/x)") || strings.Contains(md, "evil") {
		t.Errorf("md = %q", md)
	}
	md, title = ToMarkdown(nil, nil)
	if md != "" || title != "" {
		t.Errorf("empty input: %q %q", md, title)
	}
}

func TestToMarkdownHugeAndDeep(t *testing.T) {
	// More than 1 MB of HTML: cut with a note, valid UTF-8 out.
	big := "<p>" + strings.Repeat("é", maxHTML) + "</p>"
	start := time.Now()
	md, _ := ToMarkdown([]byte(big), nil)
	if !strings.Contains(md, "Page truncated") {
		t.Error("no truncation note")
	}
	// Deep nesting: flattened past maxDepth, no stack blow-up, and quick.
	deep := strings.Repeat("<div>", 5000) + "deep text" + strings.Repeat("</div>", 5000)
	md, _ = ToMarkdown([]byte(deep), nil)
	if !strings.Contains(md, "deep text") {
		t.Errorf("deep text lost: %.200q", md)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("conversion took %v", d)
	}
}

func TestToMarkdownNonUTF8DoesNotPanic(t *testing.T) {
	// Latin-1 bytes pass through as they are (JSON encoding later turns
	// them into U+FFFD); nothing breaks.
	md, _ := ToMarkdown([]byte("<p>caf\xe9 cr\xe8me</p>"), nil)
	if !strings.Contains(md, "caf") || !strings.Contains(md, "cr") {
		t.Errorf("md = %q", md)
	}
}

// --- fetch pipeline -------------------------------------------------------

// tfServe serves fixed bytes with a content type.
func tfServe(t *testing.T, ct string, body []byte) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header()["Content-Type"] = nil // no sniffing by net/http
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestDigestContentTypes(t *testing.T) {
	cases := []struct {
		name   string
		ct     string
		body   []byte
		binary bool
		want   string
	}{
		{"json", "application/json", []byte(`{"a":1}`), false, `{"a":1}`},
		{"problem json", "application/problem+json; charset=utf-8", []byte(`{"p":2}`), false, `{"p":2}`},
		{"yaml", "application/yaml", []byte("k: v\n"), false, "k: v"},
		{"plain", "text/plain", []byte("hello plain"), false, "hello plain"},
		{"xhtml", "application/xhtml+xml", []byte("<html><body><h1>X</h1></body></html>"), false, "# X"},
		{"sniffed html", "", []byte("<!DOCTYPE html><html><body><h2>Sniffed</h2></body></html>"), false, "## Sniffed"},
		{"sniffed text", "", []byte("just text"), false, "just text"},
		{"sniffed binary", "", []byte{0xff, 0xfe, 0x00, 0x81}, true, ""},
		{"bad ct params", "text/html; charset", []byte("<html><body><p>params</p></body></html>"), false, "params"},
		{"png", "image/png", []byte("\x89PNG\r\n\x1a\nxxxx"), true, ""},
		{"octet", "application/octet-stream", []byte("abc"), true, ""},
		{"text not utf8", "text/plain; charset=utf-8", []byte("bad \xff\xfe"), true, ""},
	}
	for _, c := range cases {
		srv, _ := tfServe(t, c.ct, c.body)
		out := newF(t, nil).Fetch(context.Background(), Input{URL: srv.URL + "/x"})
		if out.IsError {
			t.Errorf("%s: error %s", c.name, out.Result)
			continue
		}
		isBin := strings.HasPrefix(out.Result, "Binary content")
		if isBin != c.binary {
			t.Errorf("%s: binary=%v, want %v: %.200s", c.name, isBin, c.binary, out.Result)
		}
		if c.want != "" && !strings.Contains(out.Result, c.want) {
			t.Errorf("%s: result lacks %q: %.300s", c.name, c.want, out.Result)
		}
	}
}

func TestSniffMultibyteAtBoundary(t *testing.T) {
	// A UTF-8 text whose 4096-byte sniff window cuts a rune in half is
	// still text, not binary.
	body := []byte(strings.Repeat("a", 4095) + "é" + strings.Repeat("b", 100))
	if got := sniff(body); got != "text/plain" {
		t.Fatalf("sniff = %q, want text/plain", got)
	}
	srv, _ := tfServe(t, "", body)
	out := newF(t, nil).Fetch(context.Background(), Input{URL: srv.URL})
	if strings.HasPrefix(out.Result, "Binary content") {
		t.Fatalf("UTF-8 text saved as binary: %.200s", out.Result)
	}
	for in, want := range map[string]string{
		"":                   "text/plain",
		"  <HTML><body>":     "text/html",
		"<!doctype HTML>":    "text/html",
		"\x00\x01\x02\xff":   "application/octet-stream",
		"plain words here":   "text/plain",
		"<?xml version=1?>":  "text/plain",
		"\xe9t\xe9 latin-1 ": "application/octet-stream",
	} {
		if got := sniff([]byte(in)); got != want {
			t.Errorf("sniff(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBinarySavedWithExtensionAndPrivately(t *testing.T) {
	srv, _ := tfServe(t, "application/zip", []byte("PK\x03\x04zz"))
	dir := filepath.Join(t.TempDir(), "nested", "bin")
	f := New([]Transport{HTTP{}}, nil, dir)
	out := f.Fetch(context.Background(), Input{URL: srv.URL + "/a.zip"})
	if !strings.Contains(out.Result, ".zip") {
		t.Fatalf("no .zip extension: %s", out.Result)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 {
		t.Fatalf("bin dir: %v %v", ents, err)
	}
	fi, _ := ents[0].Info()
	if fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("saved file is not private: %v", fi.Mode())
	}
	// The same URL maps to the same file name (no pile-up of copies).
	f2 := New([]Transport{HTTP{}}, nil, dir)
	f2.Fetch(context.Background(), Input{URL: srv.URL + "/a.zip"})
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("refetch made %d files", len(ents))
	}
}

func TestBodyCapTruncates(t *testing.T) {
	body := []byte(strings.Repeat("x", maxBody+500))
	srv, _ := tfServe(t, "text/plain", body)
	p, err := HTTP{}.Fetch(context.Background(), mustURL(t, srv.URL))
	if err != nil || !p.Truncated || len(p.Body) != maxBody {
		t.Fatalf("truncated=%v len=%d err=%v", p.Truncated, len(p.Body), err)
	}
	f := newF(t, nil)
	f.RawBudget = 100
	out := f.Fetch(context.Background(), Input{URL: srv.URL, Offset: maxBody})
	if !strings.Contains(out.Result, "cut at 10 MB") {
		t.Fatalf("no cut note: %.300s", out.Result)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestHTTPSendsHeadersAndSkipsErrorBodies(t *testing.T) {
	var ua, accept string
	var bodyRead atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua, accept = r.UserAgent(), r.Header.Get("Accept")
		w.WriteHeader(http.StatusInternalServerError)
		bodyRead.Store(true)
		w.Write([]byte("internal stack trace"))
	}))
	defer srv.Close()
	out := newF(t, nil).Fetch(context.Background(), Input{URL: srv.URL})
	if !out.IsError || out.Code != 500 || strings.Contains(out.Result, "stack trace") {
		t.Fatalf("got %+v", out)
	}
	if !strings.Contains(ua, "Karya-WebFetch") || !strings.Contains(accept, "text/markdown") {
		t.Fatalf("headers: ua=%q accept=%q", ua, accept)
	}
}

func TestRedirectLoopAndChains(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/hop/"):
			var n int
			fmt.Sscanf(r.URL.Path, "/hop/%d", &n)
			if n == 0 {
				fmt.Fprint(w, "<p>landed</p>")
				return
			}
			http.Redirect(w, r, fmt.Sprintf("/hop/%d", n-1), http.StatusMovedPermanently)
		case r.URL.Path == "/abs-same":
			http.Redirect(w, r, srv.URL+"/hop/0", http.StatusFound)
		}
	}))
	defer srv.Close()
	f := newF(t, nil)
	out := f.Fetch(context.Background(), Input{URL: srv.URL + "/loop"})
	if !out.IsError || !strings.Contains(out.Result, "10 redirects") {
		t.Fatalf("loop: %+v", out)
	}
	// The loop's failure short-circuits the next try.
	if out := f.Fetch(context.Background(), Input{URL: srv.URL + "/loop"}); !strings.HasPrefix(out.Result, "Not fetched") {
		t.Fatalf("no short-circuit after a loop: %+v", out)
	}
	if out := f.Fetch(context.Background(), Input{URL: srv.URL + "/hop/9"}); out.IsError || !strings.Contains(out.Result, "landed") {
		t.Fatalf("9 hops should be followed: %+v", out)
	}
	if out := f.Fetch(context.Background(), Input{URL: srv.URL + "/hop/11"}); !out.IsError {
		t.Fatalf("11 hops should stop: %+v", out)
	}
	if out := f.Fetch(context.Background(), Input{URL: srv.URL + "/abs-same"}); out.IsError || !strings.Contains(out.Result, "landed") {
		t.Fatalf("absolute same-host redirect: %+v", out)
	}
}

func TestSameHost(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"example.com", "example.com", true},
		{"www.example.com", "example.com", true},
		{"EXAMPLE.com", "www.Example.COM", true},
		{"a.example.com", "example.com", false},
		{"example.com", "example.org", false},
		{"wwwexample.com", "example.com", false},
		{"127.0.0.1:80", "127.0.0.1:81", false},
	} {
		if got := sameHost(c.a, c.b); got != c.want {
			t.Errorf("sameHost(%q,%q) = %v", c.a, c.b, got)
		}
	}
}

func TestCancelledFetchDoesNotPoisonFailCache(t *testing.T) {
	calls := 0
	tr := Func{N: "slow", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("ok now")}, nil
	}}
	f := newF(t, nil, tr)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := f.Fetch(ctx, Input{URL: "https://example.com/c"})
	if !out.IsError {
		t.Fatalf("cancelled fetch: %+v", out)
	}
	out = f.Fetch(context.Background(), Input{URL: "https://example.com/c"})
	if out.IsError || !strings.Contains(out.Result, "ok now") {
		t.Fatalf("a cancelled fetch must not short-circuit the next one: %+v", out)
	}
}

func TestCancelledPromptPass(t *testing.T) {
	tr := Func{N: "t", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("body")}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	sum := func(c context.Context, _, _ string) (string, error) { cancel(); return "", c.Err() }
	out := newF(t, sum, tr).Fetch(ctx, Input{URL: "https://example.com/p", Prompt: "q"})
	if !out.IsError || out.Result != "web_fetch cancelled" {
		t.Fatalf("got %+v", out)
	}
}

func TestPerCallSummarizerWins(t *testing.T) {
	tr := Func{N: "t", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("body")}, nil
	}}
	def := func(context.Context, string, string) (string, error) { return "default", nil }
	call := func(context.Context, string, string) (string, error) { return "per-call", nil }
	out := newF(t, def, tr).Fetch(context.Background(), Input{URL: "https://example.com/p", Prompt: "q", Summarize: call})
	if out.Result != "per-call" {
		t.Fatalf("got %q", out.Result)
	}
}

func TestPromptPassCutsLongPages(t *testing.T) {
	long := strings.Repeat("ü", promptChars+50)
	tr := Func{N: "t", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte(long)}, nil
	}}
	var got string
	sum := func(_ context.Context, _, user string) (string, error) { got = user; return "a", nil }
	newF(t, sum, tr).Fetch(context.Background(), Input{URL: "https://example.com/l", Prompt: "q"})
	if !strings.Contains(got, "cut at 100000 characters") || strings.Count(got, "ü") != promptChars || !utf8.ValidString(got) {
		t.Fatalf("prompt pass input: %d ü, note=%v", strings.Count(got, "ü"), strings.Contains(got, "cut at"))
	}
}

func TestRawOffsetsRuneSafeAndNegative(t *testing.T) {
	text := strings.Repeat("日本語", 50) // 150 runes, 450 bytes
	tr := Func{N: "t", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain; charset=utf-8", Body: []byte(text)}, nil
	}}
	f := newF(t, nil, tr)
	f.RawBudget = 7
	out := f.Fetch(context.Background(), Input{URL: "https://example.com/j", Offset: -5})
	if !strings.Contains(out.Result, "offset=0 total=150") || !strings.Contains(out.Result, "offset=7 to read on") || !utf8.ValidString(out.Result) {
		t.Fatalf("first chunk: %s", out.Result)
	}
	out = f.Fetch(context.Background(), Input{URL: "https://example.com/j", Offset: 149})
	if !strings.Contains(out.Result, "語") || strings.Contains(out.Result, "to read on") {
		t.Fatalf("last rune: %s", out.Result)
	}
	out = f.Fetch(context.Background(), Input{URL: "https://example.com/j", Offset: 150})
	if !strings.Contains(out.Result, "End of content: the page has 150 characters") {
		t.Fatalf("at end: %s", out.Result)
	}
}

func TestDedupKeys(t *testing.T) {
	srv, hits := tfServe(t, "text/plain", []byte(strings.Repeat("z", 300)))
	f := newF(t, nil)
	f.RawBudget = 100
	in := Input{URL: srv.URL, Session: "s"}
	f.Fetch(context.Background(), in)
	if out := f.Fetch(context.Background(), in); !strings.HasPrefix(out.Result, "Already fetched") || out.IsError {
		t.Fatalf("same call twice: %+v", out)
	}
	in.Offset = 100
	if out := f.Fetch(context.Background(), in); strings.HasPrefix(out.Result, "Already fetched") {
		t.Fatal("a different offset is a different read")
	}
	in.Offset, in.Prompt = 0, "  "
	if out := f.Fetch(context.Background(), in); !strings.HasPrefix(out.Result, "Already fetched") {
		t.Fatal("a blank prompt is the same as none")
	}
	// No session: never deduped.
	for i := 0; i < 2; i++ {
		if out := f.Fetch(context.Background(), Input{URL: srv.URL}); strings.HasPrefix(out.Result, "Already fetched") {
			t.Fatal("a call without a session was deduped")
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 (cache)", hits.Load())
	}
}

func TestDedupLapsesWithTTL(t *testing.T) {
	srv, _ := tfServe(t, "text/plain", []byte("v"))
	now := time.Now()
	f := newF(t, nil)
	f.now = func() time.Time { return now }
	in := Input{URL: srv.URL, Session: "s"}
	f.Fetch(context.Background(), in)
	now = now.Add(f.ttl + time.Second)
	if out := f.Fetch(context.Background(), in); strings.HasPrefix(out.Result, "Already fetched") {
		t.Fatal("dedup outlived the cache TTL")
	}
}

func TestCacheSizeCapEvictsOldest(t *testing.T) {
	t.Setenv("KARYA_WEB_FETCH_CACHE_MB", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(strings.Repeat("x", 200<<10))) // 200 KB body + 200 KB text = 400 KB
	}))
	defer srv.Close()
	now := time.Now()
	f := newF(t, nil)
	f.now = func() time.Time { now = now.Add(time.Second); return now }
	for _, p := range []string{"/a", "/b", "/c"} { // 1.2 MB: /a goes
		f.Fetch(context.Background(), Input{URL: srv.URL + p})
	}
	if f.size > f.cacheMax {
		t.Fatalf("cache size %d over cap %d", f.size, f.cacheMax)
	}
	if _, ok := f.cache[mustURL(t, srv.URL+"/a").String()]; ok {
		t.Fatal("oldest entry not evicted")
	}
	before := hits.Load()
	f.Fetch(context.Background(), Input{URL: srv.URL + "/c"})
	if hits.Load() != before {
		t.Fatal("newest entry should still be cached")
	}
}

func TestCacheSkipsTooBigAndZeroTTL(t *testing.T) {
	t.Setenv("KARYA_WEB_FETCH_CACHE_MB", "0")
	srv, hits := tfServe(t, "text/plain", []byte("small"))
	f := newF(t, nil)
	f.Fetch(context.Background(), Input{URL: srv.URL})
	f.Fetch(context.Background(), Input{URL: srv.URL})
	if hits.Load() != 2 || len(f.cache) != 0 || f.size != 0 {
		t.Fatalf("0 MB cache still cached: hits=%d len=%d", hits.Load(), len(f.cache))
	}
	t.Setenv("KARYA_WEB_FETCH_CACHE_MB", "")
	t.Setenv("KARYA_WEB_FETCH_CACHE_TTL", "0s")
	f = newF(t, nil)
	f.Fetch(context.Background(), Input{URL: srv.URL})
	if len(f.cache) != 0 {
		t.Fatal("TTL 0 must disable the cache")
	}
}

func TestNewEnvParsing(t *testing.T) {
	for _, c := range []struct {
		mb, ttl string
		wantMax int64
		wantTTL time.Duration
	}{
		{"", "", 50 << 20, 15 * time.Minute},
		{"7", "90s", 7 << 20, 90 * time.Second},
		{"-1", "-5m", 50 << 20, 15 * time.Minute},
		{"abc", "forever", 50 << 20, 15 * time.Minute},
	} {
		t.Setenv("KARYA_WEB_FETCH_CACHE_MB", c.mb)
		t.Setenv("KARYA_WEB_FETCH_CACHE_TTL", c.ttl)
		f := New(nil, nil, "")
		if f.cacheMax != c.wantMax || f.ttl != c.wantTTL || f.RawBudget != 50_000 {
			t.Errorf("mb=%q ttl=%q: max=%d ttl=%v", c.mb, c.ttl, f.cacheMax, f.ttl)
		}
	}
}

func TestErrorPagesNotCachedRedirectsAre(t *testing.T) {
	var n atomic.Int32
	other, _ := tfServe(t, "text/plain", []byte("other"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.Redirect(w, r, other.URL+"/t", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	f := newF(t, nil)
	f.Fetch(context.Background(), Input{URL: srv.URL})
	out := f.Fetch(context.Background(), Input{URL: srv.URL})
	if n.Load() != 1 || !strings.Contains(out.Result, "status_code: 307") || out.IsError {
		t.Fatalf("redirect result: n=%d %+v", n.Load(), out)
	}
}

func TestNoTransports(t *testing.T) {
	out := New(nil, nil, t.TempDir()).Fetch(context.Background(), Input{URL: "https://example.com/"})
	if !out.IsError || !strings.Contains(out.Result, "no fetch transport") {
		t.Fatalf("got %+v", out)
	}
}

func TestFallbackNotesNameEveryFailure(t *testing.T) {
	a := Func{N: "first", F: func(context.Context, *url.URL) (*Page, error) { return nil, errors.New("first broke") }}
	b := Func{N: "second", F: func(context.Context, *url.URL) (*Page, error) {
		return nil, fmt.Errorf("%w: second missing", ErrUnavailable)
	}}
	c := Func{N: "third", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("third ok")}, nil
	}}
	out := newF(t, nil, a, b, c).Fetch(context.Background(), Input{URL: "https://example.com/f"})
	if out.Via != "third" || !strings.Contains(out.Result, "first failed: first broke") || !strings.Contains(out.Result, "second missing") {
		t.Fatalf("got %+v", out)
	}
	out = newF(t, nil, a, b).Fetch(context.Background(), Input{URL: "https://example.com/g"})
	if !out.IsError || !strings.Contains(out.Result, "first broke") || !strings.Contains(out.Result, "second missing") {
		t.Fatalf("all failed: %+v", out)
	}
}

func TestValidationErrorIsResultNotPanic(t *testing.T) {
	f := newF(t, nil)
	for _, u := range []string{"", "ftp://x.y", "https://u:p@x.y", strings.Repeat("h", 3000)} {
		out := f.Fetch(context.Background(), Input{URL: u})
		if !out.IsError || !strings.HasPrefix(out.Result, "web-fetch-") {
			t.Errorf("%.30q: %+v", u, out)
		}
	}
}

func TestStaleNoteOnPromptPass(t *testing.T) {
	t.Setenv("KARYA_WEB_FETCH_CACHE_TTL", "3h")
	tr := Func{N: "t", F: func(ctx context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("b")}, nil
	}}
	now := time.Now()
	f := newF(t, func(context.Context, string, string) (string, error) { return "ans", nil }, tr)
	f.now = func() time.Time { return now }
	f.Fetch(context.Background(), Input{URL: "https://example.com/s", Prompt: "one"})
	now = now.Add(2 * time.Hour)
	out := f.Fetch(context.Background(), Input{URL: "https://example.com/s", Prompt: "two"})
	if !strings.HasPrefix(out.Result, "ans") || !strings.Contains(out.Result, "may have changed") {
		t.Fatalf("got %q", out.Result)
	}
}
