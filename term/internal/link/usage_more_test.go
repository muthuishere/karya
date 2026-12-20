package link

import (
	"encoding/json"
	"testing"

	cw "github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/term/internal/wire"
)

// Usage frames as karyad puts them on the wire (JSON), decoded and
// translated: the context and window come from context_tokens and
// context_window only, an omitted or zero window stays 0 (unknown), and the
// turn totals pass through unchanged.
func TestUsageFrameJSONTranslate(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		js                   string
		in, out, ctx, window int
		model                string
	}{
		{"window known", `{"kind":"usage","usage":{"input_tokens":2200,"output_tokens":40,"context_tokens":1200,"context_window":200000,"model":"one/m1"}}`, 2200, 40, 1200, 200000, "one/m1"},
		{"window omitted", `{"kind":"usage","usage":{"input_tokens":2200,"context_tokens":1200}}`, 2200, 0, 1200, 0, ""},
		{"window zero", `{"kind":"usage","usage":{"input_tokens":5,"context_tokens":5,"context_window":0}}`, 5, 0, 5, 0, ""},
		{"cache fields never added", `{"kind":"usage","usage":{"input_tokens":50,"cache_read":900,"cache_write":100,"context_tokens":1050,"context_window":1000000}}`, 50, 0, 1050, 1000000, ""},
		{"context unreported (ACP/exec)", `{"kind":"usage","usage":{"input_tokens":300,"output_tokens":7,"cache_read":200}}`, 300, 7, 0, 0, ""},
		{"empty usage", `{"kind":"usage","usage":{}}`, 0, 0, 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f cw.Frame
			if err := json.Unmarshal([]byte(tc.js), &f); err != nil {
				t.Fatal(err)
			}
			u, ok := translate(f, false, false).(wire.Usage)
			if !ok {
				t.Fatalf("not a usage: %#v", translate(f, false, false))
			}
			if u.Input != tc.in || u.Output != tc.out || u.Context != tc.ctx || u.Window != tc.window || u.Model != tc.model {
				t.Errorf("got %+v, want in %d out %d ctx %d window %d model %q", u, tc.in, tc.out, tc.ctx, tc.window, tc.model)
			}
		})
	}
}

// A usage frame with no usage object is dropped, not a zero usage that
// would blank the footer.
func TestUsageFrameWithoutUsageDropped(t *testing.T) {
	if got := translate(cw.Frame{Kind: cw.KindUsage}, false, false); got != nil {
		t.Fatalf("nil usage -> %#v, want nil", got)
	}
	if got := translate(cw.Frame{Kind: cw.KindUsage, Parent: "task-1"}, false, false); got != nil {
		t.Fatalf("nil child usage -> %#v, want nil", got)
	}
}

// A sub-agent's usage is a ChildUsage under its task call (never the main
// footer's Usage): its context number and output, no window.
func TestChildUsageTranslate(t *testing.T) {
	f := cw.Frame{Kind: cw.KindUsage, Parent: "call-7", Usage: &cw.Usage{InputTokens: 9000, OutputTokens: 33, ContextTokens: 4100, ContextWindow: 200000, Model: "x/y"}}
	c, ok := translate(f, false, false).(wire.ChildUsage)
	if !ok {
		t.Fatalf("not a child usage: %#v", translate(f, false, false))
	}
	if c.Parent != "call-7" || c.Input != 4100 || c.Output != 33 {
		t.Errorf("child = %+v", c)
	}
}

// Replayed and own-session flags reach the header of a usage frame (the
// footer shows the replayed number, stats do not count it as new).
func TestUsageFrameReplayHeader(t *testing.T) {
	f := cw.Frame{Kind: cw.KindUsage, Usage: &cw.Usage{ContextTokens: 10, ContextWindow: 100}}
	u := translate(f, false, true).(wire.Usage)
	if !u.Replay {
		t.Errorf("replay flag lost: %+v", u)
	}
	if u.Context != 10 || u.Window != 100 {
		t.Errorf("replayed usage = %+v", u)
	}
}
