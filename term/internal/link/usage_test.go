package link

import (
	"testing"

	cw "github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/term/internal/wire"
)

// The footer's context is the server's context_tokens only. input_tokens
// sums a turn's calls (OpenAI-style it already includes cache reads), so
// adding cache fields to it double counts; without context_tokens the
// context is unknown.
func TestUsageContextFromServerOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		u    cw.Usage
		ctx  int
	}{
		{"openai cached not added again", cw.Usage{InputTokens: 2200, CacheRead: 1800, ContextTokens: 1200}, 1200},
		{"anthropic summed by the server", cw.Usage{InputTokens: 50, CacheRead: 900, CacheWrite: 100, ContextTokens: 1050}, 1050},
		{"not reported", cw.Usage{InputTokens: 2200, CacheRead: 1800}, 0},
	} {
		in := translate(cw.Frame{Kind: cw.KindUsage, Usage: &tc.u}, false, false).(wire.Usage)
		if in.Context != tc.ctx || in.Window != 0 {
			t.Errorf("%s: context %d window %d, want %d / 0", tc.name, in.Context, in.Window, tc.ctx)
		}
		if in.CacheRead != int(tc.u.CacheRead) || in.CacheWrite != int(tc.u.CacheWrite) {
			t.Errorf("%s: cache %d/%d, want %d/%d", tc.name, in.CacheRead, in.CacheWrite, tc.u.CacheRead, tc.u.CacheWrite)
		}
		child := translate(cw.Frame{Kind: cw.KindUsage, Parent: "task-1", Usage: &tc.u}, false, false).(wire.ChildUsage)
		if child.Input != tc.ctx {
			t.Errorf("%s: child context %d, want %d", tc.name, child.Input, tc.ctx)
		}
	}
}
