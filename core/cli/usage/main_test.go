package usage

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsageClean(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if rc := Run(args, &out, &errw); rc != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, rc, want, out.String(), errw.String())
		}
		return out.String() + errw.String()
	}
	if s := run(0, "clean"); !strings.Contains(s, "No test rows") {
		t.Fatalf("no ledger: %s", s)
	}
	p := filepath.Join(home, ".karya", "usage", "2026-12.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	real := `{"folder":"/work/proj","model":"claude-sonnet-5-5"}` + "\n"
	ledger := real + `{"folder":"/tmp/TestX12/001","model":"claude-test"}` + "\n"
	if err := os.WriteFile(p, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
	s := run(0, "clean")
	if !strings.Contains(s, "1 of 2 rows are from tests (claude-test 1)") || !strings.Contains(s, "karya usage clean --apply") {
		t.Fatalf("dry run: %s", s)
	}
	if b, _ := os.ReadFile(p); string(b) != ledger {
		t.Fatalf("dry run changed the file: %s", b)
	}
	if s := run(0, "clean", "--apply"); !strings.Contains(s, "removed; the file as it was: ") {
		t.Fatalf("apply: %s", s)
	}
	if b, _ := os.ReadFile(p); string(b) != real {
		t.Fatalf("after apply: %s", b)
	}
	run(2)
	run(2, "--apply")
	run(2, "clean", "--force")
}
