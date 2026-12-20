// Package websearch is Karya's free web search: a Provider interface with
// Go-native backends (DuckDuckGo's HTML endpoint, any SearXNG-compatible
// JSON endpoint), client-side domain filters, a per-session budget with an
// hourly refill, a concurrency cap and the text the model reads.
//
// No paid API is used. A paid backend can be added later as another
// Provider without changing the tool's schema.
package websearch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Result is one search hit.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Provider is a search backend.
type Provider interface {
	Name() string
	Search(ctx context.Context, query string, n int) ([]Result, error)
}

// Chain tries each provider in order and returns the first one that gives
// results. It fails only when every provider failed; "no results" from all
// of them is an empty slice, not an error.
type Chain []Provider

func (c Chain) Name() string {
	names := make([]string, len(c))
	for i, p := range c {
		names[i] = p.Name()
	}
	return strings.Join(names, ",")
}

func (c Chain) Search(ctx context.Context, q string, n int) ([]Result, error) {
	var errs []error
	empty := false
	for _, p := range c {
		rs, err := retryOnce(ctx, p, q, n)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
			continue
		}
		if len(rs) > 0 {
			return rs, nil
		}
		empty = true
	}
	if empty || len(c) == 0 {
		return nil, nil
	}
	return nil, errors.Join(errs...)
}

func retryOnce(ctx context.Context, p Provider, q string, n int) ([]Result, error) {
	rs, err := p.Search(ctx, q, n)
	if err == nil || ctx.Err() != nil {
		return rs, err
	}
	select {
	case <-ctx.Done():
		return nil, err
	case <-time.After(300 * time.Millisecond):
	}
	return p.Search(ctx, q, n)
}

// Request is one web_search call.
type Request struct {
	Query   string
	Allowed []string
	Blocked []string
	Max     int
}

// Validate returns numbered problems, or "" when the request is fine.
func (r Request) Validate() string {
	var probs []string
	if strings.TrimSpace(r.Query) == "" {
		probs = append(probs, "query is required")
	} else if len([]rune(strings.TrimSpace(r.Query))) < 2 {
		probs = append(probs, "query must be at least 2 characters")
	}
	if len(r.Allowed) > 0 && len(r.Blocked) > 0 {
		probs = append(probs, "Cannot specify both allowed_domains and blocked_domains in the same request")
	}
	if len(probs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("web_search input is invalid:\n")
	for i, p := range probs {
		fmt.Fprintf(&b, "%d. %s\n", i+1, p)
	}
	return b.String()
}

// Filter keeps results whose host matches allowed (when set) and drops
// results whose host matches blocked. A domain matches itself and its
// subdomains.
func Filter(rs []Result, allowed, blocked []string) []Result {
	if len(allowed) == 0 && len(blocked) == 0 {
		return rs
	}
	out := rs[:0:0]
	for _, r := range rs {
		h := hostOf(r.URL)
		if len(allowed) > 0 && !matchAny(h, allowed) {
			continue
		}
		if matchAny(h, blocked) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Hostname())
}

func matchAny(host string, domains []string) bool {
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://")
		d = strings.TrimPrefix(strings.TrimSuffix(d, "/"), "*.")
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// Format is the text the model reads.
func Format(q string, rs []Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Web search results for query: %q\n\n", q)
	if len(rs) == 0 {
		b.WriteString("No results.\n")
		return b.String()
	}
	for i, r := range rs {
		fmt.Fprintf(&b, "%d. [%s](%s)\n", i+1, r.Title, r.URL)
		if r.Snippet != "" {
			fmt.Fprintf(&b, "   %s\n", r.Snippet)
		}
	}
	b.WriteString("\nREMINDER: when you use these results in your answer, cite each source you relied on as a markdown link.\n")
	return b.String()
}

// Budget limits searches per session: Max at most, refilled by PerHour
// every hour, plus a process-wide concurrency cap.
type Budget struct {
	Max     int
	PerHour int
	now     func() time.Time

	mu sync.Mutex
	m  map[string]*bucket
	sm chan struct{}
}

type bucket struct {
	left int
	at   time.Time // last refill
	used int
}

// NewBudget reads KARYA_WEB_SEARCH_MAX (default 200),
// KARYA_WEB_SEARCH_PER_HOUR (default 100) and KARYA_WEB_SEARCH_CONCURRENCY
// (default 4).
func NewBudget() *Budget {
	return &Budget{Max: envInt("KARYA_WEB_SEARCH_MAX", 200), PerHour: envInt("KARYA_WEB_SEARCH_PER_HOUR", 100),
		sm: make(chan struct{}, envInt("KARYA_WEB_SEARCH_CONCURRENCY", 4))}
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func (b *Budget) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// Take spends one search for session. ok=false means the budget is gone;
// used is how many searches the session has run (including this one).
func (b *Budget) Take(session string) (used int, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]*bucket{}
	}
	now := b.clock()
	k := b.m[session]
	if k == nil {
		k = &bucket{left: b.Max, at: now}
		b.m[session] = k
	}
	if hrs := int(now.Sub(k.at) / time.Hour); hrs > 0 {
		k.left = min(b.Max, k.left+hrs*b.PerHour)
		k.at = k.at.Add(time.Duration(hrs) * time.Hour)
	}
	if k.left <= 0 {
		return k.used, false
	}
	k.left--
	k.used++
	return k.used, true
}

// Acquire waits for a concurrency slot; release it with the returned func.
func (b *Budget) Acquire(ctx context.Context) (func(), error) {
	if b.sm == nil {
		return func() {}, nil
	}
	select {
	case b.sm <- struct{}{}:
		return func() { <-b.sm }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Exhausted is the soft result for a spent budget.
const Exhausted = "Web search budget for this session is used up; it refills over the next hour. " +
	"Continue with what you already know or have found. Do not work around this limit by calling search " +
	"engines through bash, curl or other tools."

// Default is the free backend chain: a SearXNG instance first when
// KARYA_SEARXNG_URL names one, then DuckDuckGo's HTML endpoint, then any
// fallbacks given (Karya passes its headless browser, which gets past
// DuckDuckGo's bot check more often than plain HTTP does).
func Default(fallbacks ...Provider) Chain {
	var c Chain
	if u := strings.TrimSpace(os.Getenv("KARYA_SEARXNG_URL")); u != "" {
		c = append(c, SearXNG{BaseURL: u})
	}
	c = append(c, DuckDuckGo{})
	return append(c, fallbacks...)
}
