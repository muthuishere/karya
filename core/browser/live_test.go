package browser

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLive drives the installed browser: search, then open the first hit,
// then a second server reuses the running browser through its DevTools port.
// BROWSER_LIVE=1 only (network + a real browser).
func TestLive(t *testing.T) {
	if os.Getenv("BROWSER_LIVE") != "1" {
		t.Skip("set BROWSER_LIVE=1")
	}
	t.Setenv("KARYA_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b := &Browser{}
	defer b.Close()

	s0 := time.Now()
	rs, err := b.Search(ctx, "golang context package", 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("search incl. browser start: %v, %d results", time.Since(s0), len(rs))
	if len(rs) == 0 || !strings.HasPrefix(rs[0].URL, "http") {
		t.Fatalf("results = %+v", rs)
	}
	for _, r := range rs {
		t.Logf("  %s  %s", r.Title, r.URL)
	}
	s1 := time.Now()
	d, err := b.Read(ctx, rs[0].URL, 2000)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("open (warm): %v, title %q, %d links, text %d bytes", time.Since(s1), d.Title, len(d.Links), len(d.Text))
	if d.Text == "" {
		t.Fatal("empty page text")
	}

	// A second Browser (e.g. after a server restart) finds and reuses it.
	b2 := &Browser{}
	s2 := time.Now()
	if _, err := b2.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if b2.cmd != nil {
		t.Fatal("started a second browser instead of reusing the running one")
	}
	t.Logf("reuse attach: %v", time.Since(s2))
	b2.Close() // detaches only; it did not start the browser
}
