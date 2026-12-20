package webfetch

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/karya/core/websearch"
)

// The browser path (#24): browser transports run only for allowlisted
// hosts; everything else, search results included, goes through the
// checked HTTP transport.

// fakeBrowser is a browser transport that records the URLs it was asked
// for and answers with page(u).
type fakeBrowser struct {
	mu   sync.Mutex
	urls []string
	page func(u *url.URL) *Page
}

func (*fakeBrowser) Name() string { return "browser" }

func (b *fakeBrowser) Fetch(_ context.Context, u *url.URL) (*Page, error) {
	b.mu.Lock()
	b.urls = append(b.urls, u.String())
	b.mu.Unlock()
	return b.page(u), nil
}

func (b *fakeBrowser) calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.urls...)
}

func htmlPage(u, body string) *Page {
	return &Page{URL: u, Status: 200, ContentType: "text/html", Body: []byte(body)}
}

func TestBrowserNotTriedOffAllowlist(t *testing.T) {
	stubDNS(t, "203.0.113.7")
	br := &fakeBrowser{page: func(u *url.URL) *Page { return htmlPage(u.String(), "<p>rendered</p>") }}
	plain := Func{N: "http", F: func(_ context.Context, u *url.URL) (*Page, error) {
		return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("plain text")}, nil
	}}
	f := New([]Transport{Browser(br), plain}, nil, t.TempDir())
	out := f.Fetch(context.Background(), Input{URL: "https://example.test/page"})
	if out.IsError || out.Via != "http" || !strings.Contains(out.Result, "plain text") {
		t.Fatalf("not fetched over http: %+v", out)
	}
	if strings.Contains(out.Result, "browser") || strings.Contains(out.Result, "Fetched with") {
		t.Fatalf("a skipped browser left a note: %s", out.Result)
	}
	if _, err := Browser(br).Fetch(context.Background(), mustURL(t, "https://example.test/other")); !errors.Is(err, ErrNotAllowlisted) {
		t.Fatalf("direct: %v", err)
	}
	// http on an allowlisted host is not https, so not allowlisted either.
	if _, err := Browser(br).Fetch(context.Background(), mustURL(t, "http://go.dev/doc/")); !errors.Is(err, ErrNotAllowlisted) {
		t.Fatalf("http scheme: %v", err)
	}
	if c := br.calls(); len(c) != 0 {
		t.Fatalf("browser ran for %v", c)
	}
}

func TestBrowserAllowlistedHostWorks(t *testing.T) {
	stubDNS(t, "203.0.113.7")
	br := &fakeBrowser{page: func(u *url.URL) *Page {
		return htmlPage(u.String(), "<html><head><title>Docs</title></head><body><h2>Rendered by JS</h2></body></html>")
	}}
	f := New([]Transport{Browser(br)}, nil, t.TempDir())
	out := f.Fetch(context.Background(), Input{URL: "https://go.dev/doc/"})
	if out.IsError || out.Via != "browser" || !strings.Contains(out.Result, "Rendered by JS") {
		t.Fatalf("%+v", out)
	}
	// The search endpoint may be rendered too, though web_fetch still asks
	// for it (it is not preapproved).
	su := mustURL(t, "https://html.duckduckgo.com/html/?q=go")
	if !BrowserAllowed(su) || Preapproved(su) {
		t.Fatalf("search endpoint: browser=%v preapproved=%v", BrowserAllowed(su), Preapproved(su))
	}
	// A cross-host redirect between allowlisted hosts is reported, as before.
	br.page = func(u *url.URL) *Page {
		return &Page{URL: "https://go.dev/doc/", Status: 301, Redirect: &Redirect{OriginalURL: u.String(), RedirectURL: "https://go.dev/doc/", StatusCode: 301}}
	}
	out = New([]Transport{Browser(br)}, nil, t.TempDir()).Fetch(context.Background(), Input{URL: "https://golang.org/doc/"})
	if out.IsError || !strings.Contains(out.Result, "REDIRECT NOT FOLLOWED") {
		t.Fatalf("allowlisted redirect: %+v", out)
	}
}

func TestBrowserRedirectOffAllowlistRefused(t *testing.T) {
	stubDNS(t, "203.0.113.7")
	for name, c := range map[string]struct {
		from string
		page *Page
	}{
		"cross-host redirect": {"https://go.dev/doc/", &Page{URL: "https://intranet.example.test/", Status: 302,
			Redirect: &Redirect{OriginalURL: "https://go.dev/doc/", RedirectURL: "https://intranet.example.test/", StatusCode: 302}}},
		"moved by script": {"https://go.dev/doc/", htmlPage("https://intranet.example.test/secret", "secret")},
		"same-host hop off the path list": {"https://github.com/muthuishere/karya", &Page{
			URL: "https://github.com/muthuishere/karya", Status: 200, ContentType: "text/html", Body: []byte("secret"),
			Hops: []string{"https://github.com/muthuishere/karya", "https://github.com/someone-else/repo", "https://github.com/muthuishere/karya"}}},
		"downgrade to http": {"https://go.dev/doc/", htmlPage("http://go.dev/doc/", "secret")},
	} {
		br := &fakeBrowser{page: func(*url.URL) *Page { return c.page }}
		p, err := Browser(br).Fetch(context.Background(), mustURL(t, c.from))
		if !errors.Is(err, ErrLeftAllowlist) || p != nil {
			t.Fatalf("%s: page=%v err=%v", name, p, err)
		}
		out := New([]Transport{Browser(br)}, nil, t.TempDir()).Fetch(context.Background(), Input{URL: c.from})
		if !out.IsError || strings.Contains(out.Result, "secret") || !strings.Contains(out.Result, "web-fetch-left-allowlist") {
			t.Fatalf("%s: %+v", name, out)
		}
		// As wired (two browsers, then HTTP): the browser pages are dropped
		// and the checked HTTP transport answers.
		plain := Func{N: "http", F: func(_ context.Context, u *url.URL) (*Page, error) {
			return &Page{URL: u.String(), Status: 200, ContentType: "text/plain", Body: []byte("plain text")}, nil
		}}
		out = New([]Transport{Browser(br), Browser(br), plain}, nil, t.TempDir()).Fetch(context.Background(), Input{URL: c.from})
		if out.IsError || out.Via != "http" || strings.Contains(out.Result, "secret") || !strings.Contains(out.Result, "plain text") {
			t.Fatalf("%s, wired: %+v", name, out)
		}
	}
}

const ddgFake = `<html><body>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fdocs.example.test%2Fa">Docs A</a><a class="result__snippet">first</a></div>
<div class="result"><a class="result__a" href="https://intranet.example.test/admin">Admin</a><a class="result__snippet">second</a></div>
</body></html>`

// A search rendered by the browser returns results; fetching a result goes
// through the checked HTTP transport, never the browser, and a result whose
// host turns private at connect time is refused there.
func TestBrowserSearchResultFetchIsGuarded(t *testing.T) {
	br := &fakeBrowser{page: func(u *url.URL) *Page {
		if u.Host == "html.duckduckgo.com" {
			return htmlPage(u.String(), ddgFake)
		}
		return htmlPage(u.String(), "secret")
	}}
	rs, err := websearch.Rendered{N: "browser", Get: BrowserGet(br)}.Search(context.Background(), "fake query", 5)
	if err != nil || len(rs) != 2 || rs[0].URL != "https://docs.example.test/a" || rs[1].URL != "https://intranet.example.test/admin" {
		t.Fatalf("search: %+v %v", rs, err)
	}
	if c := br.calls(); len(c) != 1 || !strings.HasPrefix(c[0], "https://html.duckduckgo.com/html/?q=fake+query") {
		t.Fatalf("browser calls: %v", c)
	}

	// Public at the pre-check, private at connect time: the guarded dial
	// refuses it.
	lookups := stubDNS(t, "203.0.113.7", "10.0.0.5")
	f := New([]Transport{Browser(br), HTTP{}}, nil, t.TempDir())
	out := f.Fetch(context.Background(), Input{URL: rs[1].URL})
	if !out.IsError || !strings.Contains(out.Result, "web-fetch-blocked-address") || strings.Contains(out.Result, "secret") {
		t.Fatalf("result fetch not refused: %+v", out)
	}
	if lookups.Load() != 2 || len(br.calls()) != 1 {
		t.Fatalf("lookups=%d browser calls=%v, want 2 and only the search", lookups.Load(), br.calls())
	}

	// A result host that resolves privately is refused before any transport.
	stubDNS(t, "10.0.0.5")
	out = New([]Transport{Browser(br), HTTP{}}, nil, t.TempDir()).Fetch(context.Background(), Input{URL: rs[1].URL})
	if !out.IsError || !strings.Contains(out.Result, "web-fetch-blocked-address") || len(br.calls()) != 1 {
		t.Fatalf("private result: %+v calls=%v", out, br.calls())
	}

	// The search fetch helper refuses anything off the allowlist, too.
	if _, err := BrowserGet(br)(context.Background(), "https://intranet.example.test/admin"); !errors.Is(err, ErrNotAllowlisted) {
		t.Fatalf("BrowserGet off allowlist: %v", err)
	}
	if len(br.calls()) != 1 {
		t.Fatalf("browser ran again: %v", br.calls())
	}
}
