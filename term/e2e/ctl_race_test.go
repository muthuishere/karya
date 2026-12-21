package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/term/internal/ctl"
)

// TestCtlAnswersOnceListed: a script may use a UI the moment its entry
// exists, and quitting it with ctl is a success, not a broken connection.
func TestCtlAnswersOnceListed(t *testing.T) {
	for range 3 {
		// Extra env: startTUI returns at once, so the entry is seen as it appears.
		r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "early", "KARYA_CTL=on")
		var e ctl.Entry
		for deadline := time.Now().Add(20 * time.Second); e.Socket == ""; {
			fs, _ := filepath.Glob(filepath.Join(r.e.home, ".karya", "run", "ui-*.json"))
			for _, f := range fs {
				b, _ := os.ReadFile(f)
				json.Unmarshal(b, &e)
			}
			if time.Now().After(deadline) {
				t.Fatal("the UI never registered")
			}
		}
		res, err := ctl.Call(e.Socket, ctl.Request{Cmd: "type", Arg: "early bird"}, 10*time.Second)
		if err != nil || !res.OK {
			t.Fatalf("first command after the entry appeared: %v %s", err, res.Error)
		}
		if s := r.state(); !strings.Contains(s.Input, "early bird") {
			t.Fatalf("input %q", s.Input)
		}
		if out, errOut, code := r.ctl("key", "ctrl+c"); code != 0 {
			t.Fatalf("quit: exit %d %s%s", code, out, errOut)
		}
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the UI did not quit")
		}
	}
}
