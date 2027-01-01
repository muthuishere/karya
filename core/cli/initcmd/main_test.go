package initcmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/importer"
)

func TestInitAsksBeforeWriting(t *testing.T) {
	home := t.TempDir()
	cmd := filepath.Join(home, ".claude", "commands", "ship.md")
	if err := os.MkdirAll(filepath.Dir(cmd), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmd, []byte("Ship it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := importer.Env{Home: home, Root: t.TempDir(), Getenv: func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", errors.New("no") },
		HasKey:   func(string) bool { return false }, Reachable: func(string) bool { return false }}
	target := filepath.Join(importer.Target(home), "commands", "ship.md")
	for _, tc := range []struct {
		args    []string
		tty     bool
		in      string
		code    int
		written bool
	}{
		{[]string{"--dry-run"}, true, "y\n", 0, false},
		{[]string{"--json", "--yes"}, true, "", 0, false},
		{nil, false, "y\n", 0, false},
		{nil, true, "\n", 1, false},
		{nil, true, "n\n", 1, false},
		{[]string{"--nope"}, true, "", 2, false},
		{nil, true, "y\n", 0, true},
		{[]string{"--yes"}, false, "", 0, true},
	} {
		var out, errw bytes.Buffer
		code := run(tc.args, env, tc.tty, strings.NewReader(tc.in), &out, &errw)
		_, err := os.Stat(target)
		if code != tc.code || (err == nil) != tc.written {
			t.Fatalf("%v tty=%v in=%q: exit %d written %v\n%s%s", tc.args, tc.tty, tc.in, code, err == nil, out.String(), errw.String())
		}
	}
}
