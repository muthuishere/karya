package memsettings

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/memory"
)

func run(t *testing.T, home, in string, tty bool, args ...string) (int, map[string]any) {
	t.Helper()
	var out bytes.Buffer
	code := Run(args, strings.NewReader(in), tty, &out, home)
	var m map[string]any
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatalf("output not json: %q", out.String())
	}
	return code, m
}

func TestEditMemorySettings(t *testing.T) {
	home, folder := t.TempDir(), t.TempDir()
	code, m := run(t, home, `{"target":"machine","autoMemory":false,"dream":"idle","dreamIdleMinutes":20}`, false, "--json")
	if code != 0 || m["ok"] != true || m["written"] != memory.MachineFile(home) {
		t.Fatalf("%d %v", code, m)
	}
	s, _ := memory.Load(home, "")
	if s.On() || s.DreamMode() != memory.DreamIdle || s.IdleMinutes() != 20 {
		t.Fatalf("settings %+v", s)
	}
	code, m = run(t, home, `{"target":"folder","folder":"`+strings.ReplaceAll(folder, `\`, `\\`)+`","readOnly":true}`, false, "--json")
	if code != 0 || m["written"] != memory.FolderFile(folder) {
		t.Fatalf("%d %v", code, m)
	}
	for name, c := range map[string]struct {
		in   string
		tty  bool
		args []string
	}{
		"tty":         {`{}`, true, []string{"--json"}},
		"no --json":   {`{}`, false, nil},
		"unknown key": {`{"foo":1}`, false, []string{"--json"}},
		"too large":   {`{"dreamModel":"` + strings.Repeat("a", 5000) + `"}`, false, []string{"--json"}},
		"bad dream":   {`{"dream":"always"}`, false, []string{"--json"}},
		"two objects": {`{} {}`, false, []string{"--json"}},
	} {
		if code, m := run(t, home, c.in, c.tty, c.args...); code == 0 || m["ok"] != false {
			t.Errorf("%s: accepted (%v)", name, m)
		}
	}
}
