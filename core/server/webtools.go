package server

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/browser"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/webfetch"
	"github.com/muthuishere/karya/core/websearch"
)

// Web tools (docs/specs/web-tools.md):
//
//   - web_search: free, Go-native search (SearXNG when KARYA_SEARXNG_URL is
//     set, then DuckDuckGo's HTML endpoint, then that endpoint rendered by a
//     browser as a last resort). It replaces the browser-only web_search.
//   - web_fetch: reads one URL. Transports in order: the Playwright CLI
//     (optional), the headless CDP browser (core/browser, when a Chromium
//     browser is installed), plain HTTP. It replaces web_open. The browser
//     transports run only for allowlisted hosts (webfetch.Browser); every
//     other URL, and every search result, goes through the checked HTTP
//     transport.
//
// KARYA_WEB=off turns both off; KARYA_DISABLE_WEB_FETCH and
// KARYA_DISABLE_WEB_SEARCH turn off one each.

type webTools struct {
	fetch  *webfetch.Fetcher
	pw     *webfetch.Playwright
	search websearch.Provider
	budget *websearch.Budget
}

// newWebTools builds the web tools' state, or nil when they are off. b is
// the headless browser used as a fallback (may be nil).
func newWebTools(b *browser.Browser) *webTools {
	if os.Getenv("KARYA_WEB") == "off" {
		return nil
	}
	home, _ := os.UserHomeDir()
	w := &webTools{budget: websearch.NewBudget()}
	w.pw = &webfetch.Playwright{Dir: filepath.Join(home, ".karya", "cache", "playwright")}
	if os.Getenv("KARYA_DISABLE_WEB_FETCH") == "" {
		w.fetch = webfetch.New(fetchTransports(w.pw, b), nil, filepath.Join(home, ".karya", "cache", "web"))
	}
	if os.Getenv("KARYA_DISABLE_WEB_SEARCH") == "" {
		w.search = websearch.Default(searchFallbacks(w.pw, b)...)
	}
	return w
}

// fetchTransports is web_fetch's transport list. The browsers are wrapped
// in webfetch.Browser, so they run only for allowlisted hosts.
func fetchTransports(pw *webfetch.Playwright, b *browser.Browser) []webfetch.Transport {
	ts := []webfetch.Transport{webfetch.Browser(pw)}
	if b != nil {
		ts = append(ts, webfetch.Browser(browserTransport(b)))
	}
	return append(ts, webfetch.HTTP{})
}

// searchFallbacks render the search endpoint in a browser, through
// webfetch.BrowserGet (allowlisted hosts only).
func searchFallbacks(pw *webfetch.Playwright, b *browser.Browser) []websearch.Provider {
	var fb []websearch.Provider
	if pw.Available() {
		fb = append(fb, websearch.Rendered{N: "playwright-cli", Get: webfetch.BrowserGet(pw)})
	}
	if b != nil {
		fb = append(fb, websearch.Rendered{N: "browser", Get: webfetch.BrowserGet(browserHTML(b))})
	}
	return fb
}

func (w *webTools) close() {
	if w != nil && w.pw != nil {
		w.pw.Close()
	}
}

// tools returns the enabled web tools. sum gives the prompt pass for a call
// (nil when no model can run one).
func (w *webTools) tools(sum func(*tn.ToolContext) webfetch.Summarizer) []tn.Tool {
	if w == nil {
		return nil
	}
	var out []tn.Tool
	if w.search != nil {
		out = append(out, webSearchTool(w.search, w.budget))
	}
	if w.fetch != nil {
		out = append(out, webFetchTool(w.fetch, sum))
	}
	return out
}

func webSearchTool(p websearch.Provider, budget *websearch.Budget) tn.Tool {
	strs := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	return tn.Tool{
		Name: "web_search",
		Description: "Search the web (free search engines, no key). Returns titles, URLs and snippets. " +
			"Use web_fetch to read a result. Cite the sources you use as markdown links.",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{
			"query":           map[string]any{"type": "string", "description": "search query"},
			"allowed_domains": withDesc(strs, "only return results from these domains"),
			"blocked_domains": withDesc(strs, "never return results from these domains"),
			"max":             map[string]any{"type": "integer", "description": "max results (default 8)"},
		}, "required": []any{"query"}},
		Source: tn.SourceCustom,
		Hints:  &tn.ToolHints{ReadOnly: true, OpenWorld: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			req := websearch.Request{Query: str(args, "query"), Allowed: strList(args["allowed_domains"]), Blocked: strList(args["blocked_domains"]), Max: 8}
			if v, ok := args["max"].(float64); ok && v > 0 {
				req.Max = min(int(v), 25)
			}
			if msg := req.Validate(); msg != "" {
				return tn.ToolResult{Output: msg, IsError: true}, nil
			}
			ctx, cancel := webCtx(tc, 45*time.Second)
			defer cancel()
			used, ok := budget.Take(callSession(tc))
			if !ok {
				return tn.ToolResult{Output: websearch.Exhausted}, nil // soft: not an error
			}
			release, err := budget.Acquire(ctx)
			if err != nil {
				return tn.ToolResult{Output: "web_search cancelled", IsError: true}, nil
			}
			defer release()
			// Ask for more than needed so domain filters still leave enough.
			n := req.Max
			if len(req.Allowed)+len(req.Blocked) > 0 {
				n = max(n*3, 30)
			}
			rs, err := p.Search(ctx, strings.TrimSpace(req.Query), n)
			if err != nil {
				return tn.ToolResult{Output: "web_search failed: " + err.Error(), IsError: true}, nil
			}
			rs = websearch.Filter(rs, req.Allowed, req.Blocked)
			if len(rs) > req.Max {
				rs = rs[:req.Max]
			}
			return tn.ToolResult{Output: websearch.Format(req.Query, rs), Structured: rs,
				Metadata: map[string]any{"web_search_requests": 1, "session_searches": used}}, nil
		},
	}
}

func webFetchTool(f *webfetch.Fetcher, sum func(*tn.ToolContext) webfetch.Summarizer) tn.Tool {
	return tn.Tool{
		Name: "web_fetch",
		Description: "Fetch one URL and read it. With a prompt, a model reads the page and answers the prompt about it. " +
			"Without a prompt (and always for well-known documentation sites) the page comes back as markdown in chunks; pass offset to read on. " +
			"http is upgraded to https. A redirect to another host is reported, not followed: call again with the new URL. " +
			"Results are cached for a few minutes. " +
			"Browser-backed fetching (JavaScript runs) is limited to the allowlist of documentation and search sites; everything else goes through the checked HTTP path, which refuses hostnames that resolve to private or local addresses.",
		InputSchema: tn.JSONSchema{"type": "object", "properties": map[string]any{
			"url":    map[string]any{"type": "string", "description": "absolute http(s) URL"},
			"prompt": map[string]any{"type": "string", "description": "what to find or extract from the page"},
			"offset": map[string]any{"type": "integer", "description": "continue a raw read at this character offset (from the previous result)"},
		}, "required": []any{"url"}},
		Source: tn.SourceCustom,
		// Not read-only: the permission gate asks per domain, except for the
		// documentation allowlist (webAutoAllowed).
		Hints: &tn.ToolHints{ReadOnly: false, OpenWorld: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			u := str(args, "url")
			if strings.TrimSpace(u) == "" {
				return tn.ToolResult{Output: "web_fetch needs a url", IsError: true}, nil
			}
			in := webfetch.Input{URL: u, Prompt: str(args, "prompt"), Session: callSession(tc)}
			if v, ok := args["offset"].(float64); ok {
				in.Offset = int(v)
			}
			if sum != nil {
				in.Summarize = sum(tc)
			}
			ctx, cancel := webCtx(tc, 3*time.Minute)
			defer cancel()
			out := f.Fetch(ctx, in)
			return tn.ToolResult{Output: out.Result, IsError: out.IsError, Structured: out}, nil
		},
	}
}

// webSummarizer is the prompt pass for a web_fetch call: the calling
// session's model, or KARYA_WEB_FETCH_MODEL ("provider/model", e.g. a
// cheaper one) when it resolves to an HTTP provider. ACP and exec models
// cannot run a bare one-shot call, so those sessions get the raw page.
func (e *Toolnexus) webSummarizer(tc *tn.ToolContext) webfetch.Summarizer {
	p, session := e.provider, ""
	if tc != nil && tc.Ctx != nil {
		if ti, _ := tc.Ctx.Value(turnKey{}).(*turnInfo); ti != nil {
			session = ti.session
			if ti.p.BaseURL != "" || ti.p.kind() != providers.KindHTTP {
				p = ti.p
			}
		}
	}
	if ref := os.Getenv("KARYA_WEB_FETCH_MODEL"); ref != "" {
		if reg := e.Registry(); reg != nil {
			if q, err := e.fromRef(reg, ref); err == nil && q.kind() == providers.KindHTTP {
				p = q
			} else {
				log.Printf("karyad: session %s: web_fetch: KARYA_WEB_FETCH_MODEL %s unusable (%v); using the session's model", session, ref, err)
			}
		}
	}
	if p.kind() != providers.KindHTTP || p.BaseURL == "" {
		return nil
	}
	return func(ctx context.Context, system, user string) (string, error) {
		c := tn.CreateClient(tn.ClientOptions{
			BaseURL: p.BaseURL, Style: p.Style, Model: p.Model,
			APIKeyEnv: p.KeyEnv, APIKey: p.apiKey(), Headers: p.Headers,
			SystemPrompt: system, MaxTurns: 1,
			HTTPClient: e.oneShot(session, roleWeb, p), // metered (cachetel.go)
		})
		res, err := c.Run(ctx, user, nil)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(res.Text), nil
	}
}

// webAutoAllowed: a web_fetch to a documentation host on the allowlist
// runs without asking.
func webAutoAllowed(ev tn.BeforeToolEvent) bool {
	return ev.Name == "web_fetch" && webfetch.PreapprovedArgs(ev.Args)
}

// grantKey is what an "always" answer remembers. For web_fetch it is the
// domain, in the same form as a permission rule (web_fetch(domain:x)), so
// allowing one site does not allow every site.
func grantKey(ev tn.BeforeToolEvent) string {
	if ev.Name == "web_fetch" {
		if d := webfetch.Domain(ev.Args); d != "" {
			return "web_fetch(domain:" + d + ")"
		}
	}
	return ev.Name
}

// browserTransport reads a page with the headless CDP browser. It renders
// JavaScript but gives text, not HTML, and no HTTP status.
func browserTransport(b *browser.Browser) webfetch.Transport {
	return webfetch.Func{N: "browser", F: func(ctx context.Context, u *url.URL) (*webfetch.Page, error) {
		if _, ok := browser.Discover(); !ok {
			return nil, fmt.Errorf("%w: no Chrome, Brave or Edge for the headless browser", webfetch.ErrUnavailable)
		}
		d, err := b.Read(ctx, u.String(), 0)
		if err != nil {
			return nil, err
		}
		p := &webfetch.Page{URL: d.URL, Status: 200, StatusText: "OK", ContentType: "text/markdown"}
		if fu, err := url.Parse(d.URL); err == nil && fu.Host != "" &&
			strings.TrimPrefix(strings.ToLower(fu.Host), "www.") != strings.TrimPrefix(strings.ToLower(u.Host), "www.") {
			p.Redirect = &webfetch.Redirect{OriginalURL: u.String(), RedirectURL: d.URL}
			return p, nil
		}
		var sb strings.Builder
		if d.Title != "" {
			fmt.Fprintf(&sb, "# %s\n\n", d.Title)
		}
		sb.WriteString(d.Text)
		if len(d.Links) > 0 {
			sb.WriteString("\n\nLinks:\n")
			for _, l := range d.Links {
				fmt.Fprintf(&sb, "- [%s](%s)\n", l.Text, l.Href)
			}
		}
		p.Body = []byte(sb.String())
		return p, nil
	}}
}

// browserHTML loads a page with the headless CDP browser and returns its
// rendered HTML and final URL (for the search fallback).
func browserHTML(b *browser.Browser) webfetch.Transport {
	return webfetch.Func{N: "browser", F: func(ctx context.Context, u *url.URL) (*webfetch.Page, error) {
		if _, ok := browser.Discover(); !ok {
			return nil, fmt.Errorf("%w: no Chrome, Brave or Edge for the headless browser", webfetch.ErrUnavailable)
		}
		p, err := b.NewPage(ctx)
		if err != nil {
			return nil, err
		}
		defer p.Close()
		if err := p.Navigate(ctx, u.String()); err != nil {
			return nil, err
		}
		var r struct {
			URL  string `json:"url"`
			HTML string `json:"html"`
		}
		if err := p.Eval(ctx, "({url: location.href, html: document.documentElement.outerHTML})", &r); err != nil {
			return nil, err
		}
		return &webfetch.Page{URL: r.URL, Status: 200, StatusText: "OK", ContentType: "text/html", Body: []byte(r.HTML)}, nil
	}}
}

func webCtx(tc *tn.ToolContext, d time.Duration) (context.Context, context.CancelFunc) {
	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	return context.WithTimeout(parent, d)
}

func callSession(tc *tn.ToolContext) string {
	if tc != nil && tc.Ctx != nil {
		if ti, _ := tc.Ctx.Value(turnKey{}).(*turnInfo); ti != nil {
			return ti.session
		}
	}
	return ""
}

func withDesc(m map[string]any, d string) map[string]any {
	out := map[string]any{"description": d}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func str(args map[string]any, k string) string {
	s, _ := args[k].(string)
	return s
}

func strList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
	case []string:
		out = x
	case string:
		for _, s := range strings.Split(x, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
