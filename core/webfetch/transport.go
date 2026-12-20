package webfetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Page is what a transport fetched.
type Page struct {
	URL         string // final URL, after same-host redirects
	Status      int
	StatusText  string
	ContentType string
	Body        []byte
	RetryAfter  string
	Redirect    *Redirect // set when a cross-host redirect was not followed
	Truncated   bool      // Body was cut at the transport's size cap
	Hops        []string  // a browser transport's redirect chain, when it knows it
}

// Redirect is a cross-host redirect web_fetch did not follow.
type Redirect struct {
	OriginalURL string `json:"original_url"`
	RedirectURL string `json:"redirect_url"`
	StatusCode  int    `json:"status_code"`
}

// Transport fetches one URL.
type Transport interface {
	Name() string
	Fetch(ctx context.Context, u *url.URL) (*Page, error)
}

// ErrUnavailable means the transport cannot run on this machine (its
// program is missing); the fetcher moves on to the next one.
var ErrUnavailable = errors.New("transport unavailable")

// maxBody caps what a transport reads.
const maxBody = 10 << 20

// sameHost: hosts are equal, or differ only by a leading "www.".
func sameHost(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return strings.TrimPrefix(a, "www.") == strings.TrimPrefix(b, "www.")
}

// HTTP is a plain Go HTTP fetch: no JavaScript runs. Same-host redirects
// are followed (at most 10); a cross-host redirect is returned, not followed.
// Every connection is checked at connect time (guardedDial), so a redirect
// or a second DNS answer cannot reach a non-public address.
type HTTP struct {
	// Client nil = a client with a 60s timeout. A Client with no Transport
	// gets the guarded one; its own Transport is used as is.
	Client *http.Client
}

type literalKey struct{}

var guardDialer = &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

// guardedDial resolves addr itself, refuses it when any address is not
// public (unless it is the URL's own IP literal host, carried in ctx), and
// connects to the address it checked, so DNS cannot answer differently in
// between.
func guardedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		as, err := lookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			ips = append(ips, a.IP)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	lit, _ := ctx.Value(literalKey{}).(net.IP)
	for _, ip := range ips {
		if !addrAllowed(ip, lit) {
			return nil, ErrBlockedAddr
		}
	}
	for _, ip := range ips {
		var c net.Conn
		if c, err = guardDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// guardedTransport is the default transport with the connect-time check. It
// uses no proxy: a proxy would connect for us, out of the check's sight.
var guardedTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = guardedDial
	return t
}()

func (HTTP) Name() string { return "http" }

func (h HTTP) Fetch(ctx context.Context, u *url.URL) (*Page, error) {
	base := h.Client
	if base == nil {
		base = &http.Client{Timeout: 60 * time.Second}
	}
	var cross *Redirect
	c := *base
	if c.Transport == nil {
		c.Transport = guardedTransport
	}
	if ip := literalIP(u); ip != nil {
		ctx = context.WithValue(ctx, literalKey{}, ip)
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !sameHost(req.URL.Host, via[0].URL.Host) {
			st := 0
			if req.Response != nil {
				st = req.Response.StatusCode
			}
			cross = &Redirect{OriginalURL: u.String(), RedirectURL: req.URL.String(), StatusCode: st}
			return http.ErrUseLastResponse
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Karya-WebFetch/1.0)")
	req.Header.Set("Accept", "text/markdown, text/html;q=0.9, */*;q=0.8")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	p := &Page{URL: resp.Request.URL.String(), Status: resp.StatusCode, StatusText: http.StatusText(resp.StatusCode),
		ContentType: resp.Header.Get("Content-Type"), RetryAfter: resp.Header.Get("Retry-After")}
	if cross != nil {
		p.Redirect = cross
		return p, nil
	}
	if resp.StatusCode >= 400 {
		return p, nil // the body is not read for an HTTP error
	}
	p.Body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if len(p.Body) > maxBody {
		p.Body, p.Truncated = p.Body[:maxBody], true
	}
	return p, err
}

// Playwright renders the page in a headless browser through the Playwright
// CLI (`playwright-cli`, npm @playwright/cli), so JavaScript runs. The
// program is optional: when it is missing Fetch returns ErrUnavailable.
type Playwright struct {
	// Bin is the CLI path; "" = $KARYA_PLAYWRIGHT_CLI, else playwright-cli
	// on PATH.
	Bin string
	// Dir is the working directory for the CLI (it writes snapshots there).
	Dir string
	// Session names the CLI's browser session; "" = karya-<pid>.
	Session string

	mu     sync.Mutex
	opened bool
}

func (*Playwright) Name() string { return "playwright-cli" }

// errNoPlaywright is the note a fetch carries when the CLI is missing.
var errNoPlaywright = fmt.Errorf("%w: playwright-cli is not installed (npm i -g @playwright/cli, or set KARYA_PLAYWRIGHT_CLI), so JavaScript did not run", ErrUnavailable)

func (p *Playwright) bin() string {
	if p.Bin != "" {
		return p.Bin
	}
	if b := os.Getenv("KARYA_PLAYWRIGHT_CLI"); b != "" {
		return b
	}
	if b, err := exec.LookPath("playwright-cli"); err == nil {
		return b
	}
	return ""
}

// Available reports whether the CLI can be run.
func (p *Playwright) Available() bool { return p.bin() != "" }

func (p *Playwright) session() string {
	if p.Session != "" {
		return p.Session
	}
	return fmt.Sprintf("karya-%d", os.Getpid())
}

func (p *Playwright) run(ctx context.Context, args ...string) (string, error) {
	bin := p.bin()
	if bin == "" {
		return "", errNoPlaywright
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"-s=" + p.session()}, args...)...)
	if p.Dir != "" {
		os.MkdirAll(p.Dir, 0o700)
		cmd.Dir = p.Dir
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errNoPlaywright
		}
		msg := strings.TrimSpace(s + "\n" + errb.String())
		return s, fmt.Errorf("playwright-cli %s: %v: %s", args[0], err, clip(msg, 400))
	}
	return s, nil
}

// pwJS loads the URL in a fresh tab of the session and returns the
// response, its redirect chain and the rendered HTML.
const pwJS = `async page => {
  const p = await page.context().newPage();
  try {
    const r = await p.goto(%s, {waitUntil: 'domcontentloaded', timeout: 30000});
    try { await p.waitForLoadState('networkidle', {timeout: 3000}); } catch (e) {}
    const chain = [];
    for (let q = r ? r.request() : null; q; q = q.redirectedFrom()) {
      const rs = await q.response();
      chain.unshift({url: q.url(), status: rs ? rs.status() : 0});
    }
    const h = r ? r.headers() : {};
    return {status: r ? r.status() : 0, statusText: r ? r.statusText() : '', url: p.url(),
      ct: h['content-type'] || '', retryAfter: h['retry-after'] || '', chain, html: await p.content()};
  } finally { await p.close(); }
}`

func (p *Playwright) Fetch(ctx context.Context, u *url.URL) (*Page, error) {
	if !p.Available() {
		return nil, errNoPlaywright
	}
	p.mu.Lock()
	if !p.opened {
		if _, err := p.run(ctx, "open"); err != nil {
			p.mu.Unlock()
			return nil, err
		}
		p.opened = true
	}
	p.mu.Unlock()
	lit, _ := json.Marshal(u.String())
	out, err := p.run(ctx, "--raw", "run-code", fmt.Sprintf(pwJS, lit))
	if err == nil && !strings.HasPrefix(out, "{") && strings.Contains(out, "is not open") { // the session was closed under us (a JSON result is the page, whatever it says)
		p.mu.Lock()
		p.opened = false
		p.mu.Unlock()
		return nil, errors.New("playwright-cli: browser session closed; retry")
	}
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(out, "### Error") || !strings.HasPrefix(out, "{") {
		return nil, fmt.Errorf("playwright-cli: %s", clip(strings.TrimPrefix(out, "### Error\n"), 400))
	}
	var r struct {
		Status     int    `json:"status"`
		StatusText string `json:"statusText"`
		URL        string `json:"url"`
		CT         string `json:"ct"`
		RetryAfter string `json:"retryAfter"`
		HTML       string `json:"html"`
		Chain      []struct {
			URL    string `json:"url"`
			Status int    `json:"status"`
		} `json:"chain"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("playwright-cli: unreadable result: %w", err)
	}
	pg := &Page{URL: r.URL, Status: r.Status, StatusText: r.StatusText, ContentType: r.CT, RetryAfter: r.RetryAfter}
	for _, c := range r.Chain {
		pg.Hops = append(pg.Hops, c.URL)
	}
	for i := 1; i < len(r.Chain); i++ {
		nu, err := url.Parse(r.Chain[i].URL)
		if err == nil && !sameHost(nu.Host, u.Host) {
			pg.Redirect = &Redirect{OriginalURL: u.String(), RedirectURL: r.Chain[i].URL, StatusCode: r.Chain[i-1].Status}
			return pg, nil
		}
		if i > 10 {
			return nil, errors.New("stopped after 10 redirects")
		}
	}
	// Script can move the page too (location.href = …): a final URL on
	// another host is a redirect, whatever the HTTP chain says.
	if fu, err := url.Parse(r.URL); err == nil && fu.Host != "" && !sameHost(fu.Host, u.Host) {
		pg.Redirect = &Redirect{OriginalURL: u.String(), RedirectURL: r.URL, StatusCode: r.Status}
		return pg, nil
	}
	if r.Status >= 400 {
		return pg, nil
	}
	pg.Body = []byte(r.HTML)
	if pg.ContentType == "" {
		pg.ContentType = "text/html"
	}
	return pg, nil
}

// Close ends the CLI's browser session, if this process opened one.
func (p *Playwright) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.opened {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.run(ctx, "close")
	p.opened = false
}

// ErrNotAllowlisted: a browser transport was not run, as the URL is not on
// the allowlist (BrowserAllowed). The fetcher moves on without a note.
var ErrNotAllowlisted = errors.New("browser fetching is limited to the allowlist")

// ErrLeftAllowlist: a browser load redirected, or was moved by script, off
// the allowlist. Its page is dropped.
var ErrLeftAllowlist = errors.New("web-fetch-left-allowlist: the browser was redirected off the allowlist; the page was not returned")

// Browser limits a browser transport to the allowlist: t is never run for
// a URL that is not BrowserAllowed, and a page whose final URL, redirect
// target or any redirect hop is not BrowserAllowed is refused. There is no
// address check on this path; the allowlist is the boundary.
func Browser(t Transport) Transport { return browserOnly{t} }

type browserOnly struct{ t Transport }

func (b browserOnly) Name() string { return b.t.Name() }

func (b browserOnly) Fetch(ctx context.Context, u *url.URL) (*Page, error) {
	if !BrowserAllowed(u) {
		return nil, ErrNotAllowlisted
	}
	p, err := b.t.Fetch(ctx, u)
	if err != nil {
		return nil, err
	}
	seen := append([]string{p.URL}, p.Hops...)
	if p.Redirect != nil {
		seen = append(seen, p.Redirect.RedirectURL)
	}
	for _, s := range seen {
		if s == "" {
			continue
		}
		if nu, err := url.Parse(s); err != nil || !BrowserAllowed(nu) {
			return nil, ErrLeftAllowlist
		}
	}
	return p, nil
}

// BrowserGet loads an allowlisted page (a search endpoint) through the
// browser transport t, gated as Browser, and returns its HTML. A redirect,
// an HTTP error or an empty body is an error.
func BrowserGet(t Transport) func(ctx context.Context, raw string) ([]byte, error) {
	g := Browser(t)
	return func(ctx context.Context, raw string) ([]byte, error) {
		u, err := Validate(raw)
		if err != nil {
			return nil, err
		}
		p, err := g.Fetch(ctx, u)
		switch {
		case err != nil:
			return nil, err
		case p.Redirect != nil:
			return nil, fmt.Errorf("redirected to %s", p.Redirect.RedirectURL)
		case p.Status >= 400:
			return nil, fmt.Errorf("HTTP %d", p.Status)
		case len(p.Body) == 0:
			return nil, errors.New("empty page")
		}
		return p.Body, nil
	}
}

// Func adapts a function (Karya's headless CDP browser) to a Transport.
type Func struct {
	N string
	F func(ctx context.Context, u *url.URL) (*Page, error)
}

func (f Func) Name() string                                         { return f.N }
func (f Func) Fetch(ctx context.Context, u *url.URL) (*Page, error) { return f.F(ctx, u) }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
