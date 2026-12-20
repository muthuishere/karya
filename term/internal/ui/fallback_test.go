package ui

import (
	"strings"
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

func TestFallbackNoticeUpdatesModel(t *testing.T) {
	m := New(Config{Model: "a/x"})
	m.Update(InMsg{wire.Notice{Text: "a/x failed (credit): switching to b/y"}})
	if m.usage.Model != "b/y" || m.fellFrom != "a/x" || !strings.Contains(footer(m), "↪ b/y") {
		t.Fatalf("model %q from %q footer %q", m.usage.Model, m.fellFrom, footer(m))
	}
	m.Update(InMsg{wire.Notice{Text: "b/y failed (rate): switching to c/z"}})
	if m.fellFrom != "a/x" || m.usage.Model != "c/z" { // the first model is the one it fell from
		t.Fatalf("model %q from %q", m.usage.Model, m.fellFrom)
	}
	if _, _, ok := fallbackNotice("rate limited; retrying at 10:00"); ok {
		t.Fatal("other notices are not switches")
	}
}
