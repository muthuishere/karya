package server

import (
	"testing"

	"github.com/muthuishere/karya/core/codemode"
)

// The offline catalogue (karya code check/ops) knows every tool a real
// engine gives a session, MCP servers' tools aside.
func TestCodeModeOfflineOpsMatchEngine(t *testing.T) {
	e, _ := cmEngine(t, nil)
	reg := CodeModeOps(e.root)
	for _, tl := range e.tk.Load().Tools() {
		switch tl.Name {
		case "probe", "spywrite", "slow":
			continue
		}
		if _, ok := reg.Lookup("tools." + codemode.Segment(tl.Name)); !ok {
			t.Errorf("tool %s is missing from CodeModeOps (add it to karyaHostTools)", tl.Name)
		}
	}
}
