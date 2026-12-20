package stage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A taken dotfile gets ".env-1", not "-1.env"; other names keep their
// extension last.
func TestNumberedNames(t *testing.T) {
	for in, want := range map[string]string{
		"/r/report.pdf":     "/r/report-1.pdf",
		"/r/Makefile":       "/r/Makefile-1",
		"/r/.env":           "/r/.env-1",
		"/r/.config.json":   "/r/.config-1.json",
		"/r/archive.tar.gz": "/r/archive.tar-1.gz",
		"/r/日本語.md":         "/r/日本語-1.md",
	} {
		if got := numbered(filepath.FromSlash(in), 1); got != filepath.FromSlash(want) {
			t.Errorf("numbered(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStageDotfileTaken(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, ".env"), []byte("mine"), 0o600)
	rs := Stage(context.Background(), root, []Spec{{"f", ".env"}}, store(t, map[string]string{"f": "theirs"}))
	if rs[0].Err != nil || rs[0].Saved != ".env-1" || !rs[0].Renamed {
		t.Fatalf("%+v", rs[0])
	}
}

// Unicode and spaced paths, an empty file, a nested new folder, a path
// with "./" and a trailing slash cleaned.
func TestStageOddButValidPaths(t *testing.T) {
	root := t.TempDir()
	st := store(t, map[string]string{"a": "α", "empty": "", "b.v2": "b"})
	rs := Stage(context.Background(), root, []Spec{
		{"a", "données/résumé final.txt"},
		{"empty", "./x/empty"},
		{"b.v2", "deep/er/still/b.bin"},
	}, st)
	want := []string{"données/résumé final.txt", "x/empty", "deep/er/still/b.bin"}
	for i, r := range rs {
		if r.Err != nil || r.Saved != want[i] || r.Renamed {
			t.Fatalf("%d: %+v", i, r)
		}
		fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(want[i])))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode %v", want[i], fi.Mode())
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "données", "résumé final.txt")); string(b) != "α" {
		t.Fatalf("content %q", b)
	}
}

// A path through an existing file fails alone; a path naming an existing
// directory gets a numbered name instead of touching the directory.
func TestStageThroughFileAndOntoDir(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "afile"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(root, "adir"), 0o755)
	st := store(t, map[string]string{"f": "y"})
	rs := Stage(context.Background(), root, []Spec{{"f", "afile/inner.txt"}, {"f", "adir"}, {"f", "ok.txt"}}, st)
	if rs[0].Err == nil || !strings.Contains(rs[0].Err.Error(), "not a directory") {
		t.Fatalf("through a file: %+v", rs[0])
	}
	if rs[1].Err != nil || rs[1].Saved != "adir-1" {
		t.Fatalf("onto a dir: %+v", rs[1])
	}
	if rs[2].Err != nil {
		t.Fatalf("third failed: %+v", rs[2])
	}
	if b, _ := os.ReadFile(filepath.Join(root, "afile")); string(b) != "x" {
		t.Fatal("file changed")
	}
}

// A symlink as the final component is refused (it would land the bytes
// wherever it points), and a dangling one too.
func TestStageRefusesSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root, outside := t.TempDir(), t.TempDir()
	os.Symlink(filepath.Join(outside, "target.txt"), filepath.Join(root, "dangling.txt"))
	rs := Stage(context.Background(), root, []Spec{{"f", "dangling.txt"}}, store(t, map[string]string{"f": "y"}))
	if rs[0].Err == nil {
		t.Fatalf("symlink target accepted: %+v", rs[0])
	}
	if _, err := os.Stat(filepath.Join(outside, "target.txt")); err == nil {
		t.Fatal("wrote through the symlink")
	}
}

// Parse: the id is everything before the first colon, so a path may hold
// colons; ids with odd characters are refused; exactly MaxFiles is fine.
func TestParseMore(t *testing.T) {
	s, err := Parse([]string{"f1:a:b.txt"})
	if err != nil || s[0].Path != "a:b.txt" {
		t.Fatalf("%+v %v", s, err)
	}
	for _, bad := range []string{"-x:a", ".x:a", "a b:c", "a..b:c", strings.Repeat("a", 129) + ":c", "ü:c"} {
		if _, err := Parse([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	ok := make([]string, MaxFiles)
	for i := range ok {
		ok[i] = "f:x"
	}
	if _, err := Parse(ok); err != nil {
		t.Fatal(err)
	}
	if s, err := Parse(nil); err != nil || len(s) != 0 {
		t.Fatal("empty")
	}
}

// The store refuses ids that would leave its folder.
func TestLocalStoreRefusesBadIDsMore(t *testing.T) {
	st := store(t, map[string]string{"ok": "1"})
	for _, id := range []string{"../ok", "a/b", "..", ""} {
		if _, err := st.Fetch(context.Background(), id); err == nil {
			t.Errorf("%q fetched", id)
		}
	}
	rc, err := st.Fetch(context.Background(), "ok")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "1" {
		t.Fatal(string(b))
	}
}

// DefaultStore: KARYA_FILESTORE, else ~/.karya/files.
func TestDefaultStoreMore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("KARYA_FILESTORE", "")
	if d := DefaultStore().Dir; d != filepath.Join(home, ".karya", "files") {
		t.Fatal(d)
	}
	t.Setenv("KARYA_FILESTORE", "/x/y")
	if d := DefaultStore().Dir; d != "/x/y" {
		t.Fatal(d)
	}
}

// A fetch that fails half way leaves no file and no temp behind.
type failing struct{}

func (failing) Fetch(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader("part"), errReader{})), nil
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("network gone") }

func TestStageFailedFetchLeavesNothing(t *testing.T) {
	root := t.TempDir()
	rs := Stage(context.Background(), root, []Spec{{"f", "out.bin"}}, failing{})
	if rs[0].Err == nil || !strings.Contains(rs[0].Err.Error(), "network gone") {
		t.Fatalf("%+v", rs[0])
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}
