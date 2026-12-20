//go:build !windows

package e2e

import (
	"strings"
	"testing"
	"time"
)

// TestCompactSlashCommandInTheRealBinary: /compact in a real terminal folds
// the older turns into a summary, says so in one line, and the next request
// to the model carries the summary and not the first prompt.
func TestCompactSlashCommandInTheRealBinary(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		if strings.Contains(c.sysText, "You condense an agent's working history") {
			return reply{text: "SUMMARY-OF-EARLIER-WORK"}
		}
		return reply{text: strings.Repeat("a long answer line. ", 40)}
	})
	r := startTUI(t, configJSON(map[string]*fakeAPI{"fake": api}, nil), "fake/m1", "compactrun")
	for _, p := range []string{"first question about the repo layout", "second question"} {
		r.must("send", p)
		r.must("wait", "idle", "--timeout", "30s")
	}
	before := len(api.all())

	r.must("send", "/compact")
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(r.screen(), "compacted: ") {
		if time.Now().After(deadline) {
			t.Fatalf("/compact never answered:\n%s", r.screen())
		}
		time.Sleep(100 * time.Millisecond)
	}

	r.must("send", "third question")
	r.must("wait", "idle", "--timeout", "30s")
	calls := api.all()[before:]
	last := string(calls[len(calls)-1].Raw)
	if len(calls) < 2 || strings.Contains(last, "first question about the repo layout") ||
		!strings.Contains(last, "SUMMARY-OF-EARLIER-WORK") || !strings.Contains(last, "second question") || !strings.Contains(last, "third question") {
		t.Fatalf("request after /compact (of %d calls):\n%s", len(calls), last)
	}
}
