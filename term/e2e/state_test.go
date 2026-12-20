//go:build !windows

package e2e

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// A script that reads stream-json sees the session go working, then idle,
// on every harness.
func TestStreamJSONCarriesState(t *testing.T) {
	for _, harness := range []string{"standard", "freehand", "codemode"} {
		t.Run(harness, func(t *testing.T) {
			api := newFakeAPI(t, "openai", func(c apiCall) reply {
				if _, at := userTurn(c); len(resultsSince(c, at)) == 0 {
					return shellStep(c, "echo hi")
				}
				return reply{text: "done"}
			})
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			t.Cleanup(func() { e.stopServer(dir) })
			cmd := exec.Command(e.bin, "-p", "--dir", dir, "--output-format", "stream-json", "--bypass", "--harness", harness, "say hi")
			cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("karya -p: %v\n%s", err, out)
			}
			var kinds, states []string
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				var f struct{ Kind, State string }
				if json.Unmarshal([]byte(line), &f) != nil {
					t.Fatalf("not a JSON line: %q", line)
				}
				kinds = append(kinds, f.Kind)
				if f.Kind == "state" {
					states = append(states, f.State)
				}
			}
			if got := strings.Join(states, " "); got != "working idle" {
				t.Fatalf("states = %q, want \"working idle\" (kinds %v)", got, kinds)
			}
			if n := len(kinds); n < 2 || kinds[n-1] != "done" || kinds[n-2] != "state" {
				t.Fatalf("idle is not the frame before done: %v", kinds)
			}
		})
	}
}
