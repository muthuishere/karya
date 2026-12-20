package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Page is one tab, closed after use so parallel calls never share state.
type Page struct {
	c       *conn
	target  string
	session string
}

// NewPage opens a blank tab.
func (b *Browser) NewPage(ctx context.Context) (*Page, error) {
	c, err := b.ensure(ctx)
	if err != nil {
		return nil, err
	}
	var t struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &t); err != nil {
		return nil, err
	}
	var a struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &a); err != nil {
		return nil, err
	}
	p := &Page{c: c, target: t.TargetID, session: a.SessionID}
	// Headless Chrome names itself "HeadlessChrome" in its user agent, which
	// search pages answer with empty results or a captcha. Send the same UA a
	// normal Chrome of this version sends.
	var ua string
	if err := p.Eval(ctx, "navigator.userAgent", &ua); err == nil && strings.Contains(ua, "HeadlessChrome") {
		p.c.call(ctx, p.session, "Network.setUserAgentOverride", map[string]any{"userAgent": strings.ReplaceAll(ua, "HeadlessChrome", "Chrome")}, nil)
	}
	return p, nil
}

// Close closes the tab.
func (p *Page) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p.c.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": p.target}, nil)
}

// Navigate loads u and waits for the document to finish loading (bounded),
// then a short settle for script-rendered content.
func (p *Page) Navigate(ctx context.Context, u string) error {
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := p.c.call(ctx, p.session, "Page.navigate", map[string]any{"url": u}, &r); err != nil {
		return err
	}
	if r.ErrorText != "" {
		return fmt.Errorf("navigate %s: %s", u, r.ErrorText)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var state string
		if err := p.Eval(ctx, "document.readyState", &state); err == nil && state == "complete" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(400 * time.Millisecond):
	}
	return nil
}

// Eval runs a JS expression in the page and decodes its value into out.
func (p *Page) Eval(ctx context.Context, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := p.c.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.Exception != nil {
		return fmt.Errorf("js: %s", r.Exception.Text)
	}
	if out == nil || len(r.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

// Doc is a page reduced to what a model can read.
type Doc struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
	Links []Link `json:"links"`
}

type Link struct {
	Text string `json:"t"`
	Href string `json:"h"`
}

// readJS keeps the readable text of the page (no scripts, styles, nav,
// headers, footers) and its distinct http(s) links.
const readJS = `(() => {
  const root = (document.querySelector('main, article, [role=main]') || document.body);
  if (!root) return {title: document.title, url: location.href, text: '', links: []};
  const c = root.cloneNode(true);
  c.querySelectorAll('script,style,noscript,svg,nav,footer,header,iframe,form,[aria-hidden=true]').forEach(e => e.remove());
  const text = (c.innerText || c.textContent || '').replace(/[ \t\u00a0]+/g, ' ').replace(/ *\n */g, '\n').replace(/\n{3,}/g, '\n\n').trim();
  const seen = new Set(), links = [];
  for (const a of document.querySelectorAll('a[href]')) {
    const h = a.href, t = (a.innerText || '').trim().replace(/\s+/g, ' ');
    if (!/^https?:/.test(h) || !t || seen.has(h)) continue;
    seen.add(h); links.push({t: t.slice(0, 120), h});
    if (links.length >= 80) break;
  }
  return {title: document.title, url: location.href, text, links};
})()`

// Read loads u and returns its readable content, text clipped to max bytes.
func (b *Browser) Read(ctx context.Context, u string, max int) (Doc, error) {
	p, err := b.NewPage(ctx)
	if err != nil {
		return Doc{}, err
	}
	defer p.Close()
	if err := p.Navigate(ctx, u); err != nil {
		return Doc{}, err
	}
	var d Doc
	if err := p.Eval(ctx, readJS, &d); err != nil {
		return Doc{}, err
	}
	if max > 0 && len(d.Text) > max {
		d.Text = d.Text[:max] + "\n…[truncated]"
	}
	return d, nil
}

// Result is one search hit.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

const ddgJS = `(() => [...document.querySelectorAll('.result')].map(r => {
  const a = r.querySelector('a.result__a'); const s = r.querySelector('.result__snippet');
  return a ? {title: a.innerText.trim(), url: a.href, snippet: s ? s.innerText.trim() : ''} : null;
}).filter(Boolean))()`

// Search runs a web search (DuckDuckGo's HTML results page, no key needed)
// and returns up to n hits.
func (b *Browser) Search(ctx context.Context, q string, n int) ([]Result, error) {
	p, err := b.NewPage(ctx)
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if err := p.Navigate(ctx, "https://html.duckduckgo.com/html/?q="+url.QueryEscape(q)); err != nil {
		return nil, err
	}
	var rs []Result
	if err := p.Eval(ctx, ddgJS, &rs); err != nil {
		return nil, err
	}
	for i := range rs {
		rs[i].URL = unwrapDDG(rs[i].URL)
	}
	if n > 0 && len(rs) > n {
		rs = rs[:n]
	}
	return rs, nil
}

// unwrapDDG turns DuckDuckGo's redirect link into the target URL.
func unwrapDDG(h string) string {
	u, err := url.Parse(h)
	if err != nil || !strings.Contains(u.Host, "duckduckgo.com") {
		return h
	}
	if t := u.Query().Get("uddg"); t != "" {
		return t
	}
	return h
}
