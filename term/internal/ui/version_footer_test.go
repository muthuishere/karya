package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The footer carries the build version, so the user can tell which binary the
// terminal is without leaving the session.
func TestFooterShowsVersion(t *testing.T) {
	old := Version
	Version = "v9.8.7"
	t.Cleanup(func() { Version = old })
	m, _ := newM(t, Config{}, 140, 30)
	if f := footer(m); !strings.Contains(f, "v9.8.7") {
		t.Fatalf("footer has no version: %q", f)
	}
	// still exactly the window wide, so nothing wraps
	m2, _ := newM(t, Config{}, 100, 30)
	if w := ansi.StringWidth(m2.statusLine()); w != 100 {
		t.Fatalf("footer width %d, want 100", w)
	}
}
