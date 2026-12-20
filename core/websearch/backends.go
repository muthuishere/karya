package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// userAgent is a plain desktop browser string; DuckDuckGo answers unknown
// agents with a challenge page.
const userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"

func httpClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// DuckDuckGo searches DuckDuckGo's no-JavaScript HTML endpoint. No key.
type DuckDuckGo struct {
	BaseURL string // default https://html.duckduckgo.com/html/
	Client  *http.Client
}

func (d DuckDuckGo) Name() string { return "duckduckgo" }

func (d DuckDuckGo) Search(ctx context.Context, q string, n int) ([]Result, error) {
	base := d.BaseURL
	if base == "" {
		base = "https://html.duckduckgo.com/html/"
	}
	form := url.Values{"q": {q}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient(d.Client).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 202 is DuckDuckGo's "anomaly" (bot check) page.
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	doc, err := html.Parse(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	rs := parseDDG(doc)
	if n > 0 && len(rs) > n {
		rs = rs[:n]
	}
	return rs, nil
}

func parseDDG(doc *html.Node) []Result {
	var rs []Result
	var walk func(*html.Node)
	walk = func(nd *html.Node) {
		if nd.Type == html.ElementNode && hasClass(nd, "result") && !hasClass(nd, "result--ad") {
			var r Result
			if a := find(nd, func(x *html.Node) bool { return x.Data == "a" && hasClass(x, "result__a") }); a != nil {
				r.Title = text(a)
				r.URL = UnwrapDDG(attr(a, "href"))
			}
			if s := find(nd, func(x *html.Node) bool { return hasClass(x, "result__snippet") }); s != nil {
				r.Snippet = text(s)
			}
			if r.URL != "" && r.Title != "" {
				rs = append(rs, r)
			}
			return
		}
		for c := nd.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return rs
}

// UnwrapDDG turns DuckDuckGo's redirect link into the target URL.
func UnwrapDDG(h string) string {
	if strings.HasPrefix(h, "//") {
		h = "https:" + h
	}
	u, err := url.Parse(h)
	// A relative /l/ link is DuckDuckGo's own redirect too.
	if err != nil || !strings.Contains(u.Host, "duckduckgo.com") && !(u.Host == "" && strings.HasPrefix(u.Path, "/l/")) {
		return h
	}
	if t := u.Query().Get("uddg"); t != "" {
		return t
	}
	return h
}

// Rendered runs DuckDuckGo's HTML search in a browser, which gets past the
// bot check more often than plain HTTP. Get loads one page and returns its
// HTML; Karya passes webfetch.BrowserGet, which only loads allowlisted
// hosts. The results are data: reading one goes through web_fetch.
type Rendered struct {
	N   string
	Get func(ctx context.Context, url string) ([]byte, error)
}

func (r Rendered) Name() string { return r.N }

func (r Rendered) Search(ctx context.Context, q string, n int) ([]Result, error) {
	body, err := r.Get(ctx, "https://html.duckduckgo.com/html/?"+url.Values{"q": {q}}.Encode())
	if err != nil {
		return nil, err
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	rs := parseDDG(doc)
	if n > 0 && len(rs) > n {
		rs = rs[:n]
	}
	return rs, nil
}

// SearXNG queries a SearXNG-compatible JSON endpoint
// (GET <base>/search?q=…&format=json). The instance must allow the json
// format.
type SearXNG struct {
	BaseURL string
	Client  *http.Client
}

func (s SearXNG) Name() string { return "searxng" }

func (s SearXNG) Search(ctx context.Context, q string, n int) ([]Result, error) {
	u := strings.TrimSuffix(s.BaseURL, "/") + "/search?" + url.Values{"q": {q}, "format": {"json"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient(s.Client).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var body struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("bad JSON: %w", err)
	}
	var rs []Result
	for _, r := range body.Results {
		if r.URL == "" {
			continue
		}
		rs = append(rs, Result{Title: strings.TrimSpace(r.Title), URL: r.URL, Snippet: strings.TrimSpace(r.Content)})
		if n > 0 && len(rs) >= n {
			break
		}
	}
	return rs, nil
}

func hasClass(n *html.Node, c string) bool {
	for _, f := range strings.Fields(attr(n, "class")) {
		if f == c {
			return true
		}
	}
	return false
}

func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

func find(n *html.Node, ok func(*html.Node) bool) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && ok(c) {
			return c
		}
		if f := find(c, ok); f != nil {
			return f
		}
	}
	return nil
}

func text(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}
