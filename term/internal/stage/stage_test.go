package stage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func store(t *testing.T, files map[string]string) LocalStore {
	d := t.TempDir()
	for id, body := range files {
		os.WriteFile(filepath.Join(d, id), []byte(body), 0o600)
	}
	return LocalStore{Dir: d}
}

func TestParse(t *testing.T) {
	s, err := Parse([]string{"f1:docs/a.txt", "f2:b.pdf"})
	if err != nil || len(s) != 2 || s[0].ID != "f1" || s[0].Path != "docs/a.txt" {
		t.Fatalf("%+v %v", s, err)
	}
	for _, bad := range []string{"nopath", ":x", "f1:", "../id:x", "a/b:x"} {
		if _, err := Parse([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	many := make([]string, MaxFiles+1)
	for i := range many {
		many[i] = fmt.Sprintf("f%d:x%d", i, i)
	}
	if _, err := Parse(many); err == nil {
		t.Fatal("more than MaxFiles accepted")
	}
}

func TestStageNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	st := store(t, map[string]string{"f1": "new bytes", "f2": "second"})
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "a.txt"), []byte("mine"), 0o644)
	rs := Stage(context.Background(), root, []Spec{{"f1", "docs/a.txt"}, {"f2", "docs/a.txt"}, {"f1", "new/dir/c.txt"}}, st)
	for _, r := range rs {
		if r.Err != nil {
			t.Fatalf("%+v", r)
		}
	}
	if rs[0].Saved != "docs/a-1.txt" || !rs[0].Renamed || rs[1].Saved != "docs/a-2.txt" || rs[2].Saved != "new/dir/c.txt" || rs[2].Renamed {
		t.Fatalf("saved as %q %q %q", rs[0].Saved, rs[1].Saved, rs[2].Saved)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "docs", "a.txt")); string(b) != "mine" {
		t.Fatalf("existing file overwritten: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "docs", "a-1.txt")); string(b) != "new bytes" {
		t.Fatalf("staged content %q", b)
	}
	ents, _ := os.ReadDir(filepath.Join(root, "docs"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestStageRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	st := store(t, map[string]string{"f1": "x"})
	paths := []string{"../x", "a/../../x", "/etc/x", ".", tempPrefix + "zz"}
	if runtime.GOOS == "windows" {
		paths = append(paths, `C:\x`, `\\server\share\x`)
	}
	if runtime.GOOS != "windows" {
		os.Symlink(outside, filepath.Join(root, "link"))
		paths = append(paths, "link/x")
	}
	for _, p := range paths {
		rs := Stage(context.Background(), root, []Spec{{"f1", p}}, st)
		if rs[0].Err == nil {
			t.Errorf("%q accepted (saved %s)", p, rs[0].Saved)
		}
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatal("wrote through the symlink")
	}
}

func TestStageMissingIDFailsAlone(t *testing.T) {
	root := t.TempDir()
	st := store(t, map[string]string{"ok": "y"})
	rs := Stage(context.Background(), root, []Spec{{"missing", "a"}, {"ok", "b"}}, st)
	if rs[0].Err == nil || rs[1].Err != nil {
		t.Fatalf("%+v", rs)
	}
}

func TestSweepStaleTempOnly(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, tempPrefix+"old")
	fresh := filepath.Join(dir, tempPrefix+"fresh")
	other := filepath.Join(dir, "keep.txt")
	for _, p := range []string{old, fresh, other} {
		os.WriteFile(p, []byte("x"), 0o600)
	}
	past := time.Now().Add(-2 * StaleAfter)
	os.Chtimes(old, past, past)
	os.Chtimes(other, past, past)
	sweep(dir, time.Now())
	if _, err := os.Stat(old); err == nil {
		t.Fatal("stale temp kept")
	}
	for _, p := range []string{fresh, other} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed", p)
		}
	}
}
