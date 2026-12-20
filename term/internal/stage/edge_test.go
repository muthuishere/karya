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

func TestNumbered(t *testing.T) {
	sep := string(filepath.Separator)
	for _, c := range []struct {
		target string
		i      int
		want   string
	}{
		{"a.txt", 0, "a.txt"},
		{"a.txt", 1, "a-1.txt"},
		{"dir" + sep + "report.pdf", 12, "dir" + sep + "report-12.pdf"},
		{"archive.tar.gz", 1, "archive.tar-1.gz"},
		{"Makefile", 2, "Makefile-2"},
		{".env", 1, ".env-1"},
		{"d.x" + sep + ".gitignore", 1, "d.x" + sep + ".gitignore-1"},
		{"d.x" + sep + "noext", 1, "d.x" + sep + "noext-1"},
		{"trailing.", 1, "trailing-1."},
	} {
		if got := numbered(c.target, c.i); got != c.want {
			t.Errorf("numbered(%q, %d) = %q, want %q", c.target, c.i, got, c.want)
		}
	}
}

func TestStageDotfileCollision(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, ".env"), []byte("mine"), 0o644)
	rs := Stage(context.Background(), root, []Spec{{"f", ".env"}}, store(t, map[string]string{"f": "new"}))
	if rs[0].Err != nil || rs[0].Saved != ".env-1" {
		t.Fatalf("%+v", rs[0])
	}
}

func TestParseEdgeCases(t *testing.T) {
	good := map[string]Spec{
		"id:a:b.txt":          {"id", "a:b.txt"}, // only the first colon splits
		"A.b-c_9:x":           {"A.b-c_9", "x"},
		"f:dir/sub/file name": {"f", "dir/sub/file name"},
	}
	for in, want := range good {
		s, err := Parse([]string{in})
		if err != nil || len(s) != 1 || s[0] != want {
			t.Errorf("Parse(%q) = %+v, %v", in, s, err)
		}
	}
	for _, bad := range []string{".hidden:x", "-x:y", "a b:c", strings.Repeat("a", 129) + ":x", "a..b:x", "é:x", "id", ""} {
		if _, err := Parse([]string{bad}); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
	if s, err := Parse(nil); err != nil || len(s) != 0 {
		t.Fatal("no pairs")
	}
	exact := make([]string, MaxFiles)
	for i := range exact {
		exact[i] = "f:x"
	}
	if _, err := Parse(exact); err != nil {
		t.Fatalf("exactly MaxFiles: %v", err)
	}
}

func TestLocalStoreRefusesBadIDs(t *testing.T) {
	st := store(t, map[string]string{"ok": "x"})
	for _, id := range []string{"../ok", "a/b", "..", ".", "", "ok/../ok"} {
		if rc, err := st.Fetch(context.Background(), id); err == nil {
			rc.Close()
			t.Errorf("Fetch(%q) allowed", id)
		}
	}
	rc, err := st.Fetch(context.Background(), "ok")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if _, err := st.Fetch(context.Background(), "nope"); err == nil || !strings.Contains(err.Error(), "not in") {
		t.Fatalf("missing: %v", err)
	}
}

func TestDefaultStore(t *testing.T) {
	t.Setenv("KARYA_FILESTORE", "/custom/store")
	if DefaultStore().Dir != "/custom/store" {
		t.Fatal("env not used")
	}
	home := t.TempDir()
	t.Setenv("KARYA_FILESTORE", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if DefaultStore().Dir != filepath.Join(home, ".karya", "files") {
		t.Fatalf("default: %s", DefaultStore().Dir)
	}
}

func TestSafeTargetEdgeCases(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(root, "dir"), 0o755)
	ok := []string{"a", "dir/a", "./a", "dir/./b", "new/deep/c", "dir/../d", "..name", "a..b"}
	bad := []string{"", ".", "..", "../a", "dir/../../a", "/abs", `\back`, "file/child", "dir/" + tempPrefix + "x"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `C:x`, `D:\y`)
	}
	for _, p := range ok {
		if got, err := safeTarget(root, p); err != nil || !strings.HasPrefix(got, root) {
			t.Errorf("safeTarget(%q) = %q, %v", p, got, err)
		}
	}
	for _, p := range bad {
		if got, err := safeTarget(root, p); err == nil {
			t.Errorf("safeTarget(%q) accepted: %q", p, got)
		}
	}
}

func TestStageSymlinkedFinalComponentRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(outside, []byte("keep"), 0o644)
	os.Symlink(outside, filepath.Join(root, "link.txt"))
	os.Symlink(filepath.Join(t.TempDir(), "dangling"), filepath.Join(root, "dangle.txt"))
	st := store(t, map[string]string{"f": "evil"})
	for _, p := range []string{"link.txt", "dangle.txt"} {
		rs := Stage(context.Background(), root, []Spec{{"f", p}}, st)
		if rs[0].Err == nil {
			t.Errorf("%s: staged through a symlink as %s", p, rs[0].Saved)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("symlink target overwritten")
	}
}

func TestStageIntoExistingDirectoryName(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "taken"), 0o755)
	rs := Stage(context.Background(), root, []Spec{{"f", "taken"}}, store(t, map[string]string{"f": "x"}))
	if rs[0].Err != nil || rs[0].Saved != "taken-1" || !rs[0].Renamed {
		t.Fatalf("%+v", rs[0])
	}
	if fi, _ := os.Stat(filepath.Join(root, "taken")); !fi.IsDir() {
		t.Fatal("directory replaced")
	}
}

type errFetcher struct{ r io.Reader }

func (f errFetcher) Fetch(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(f.r), nil
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("network dropped") }

func TestStageReadErrorLeavesNothing(t *testing.T) {
	root := t.TempDir()
	rs := Stage(context.Background(), root, []Spec{{"f", "out.bin"}}, errFetcher{failingReader{}})
	if rs[0].Err == nil || !strings.Contains(rs[0].Err.Error(), "network dropped") {
		t.Fatalf("%+v", rs[0])
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 0 {
		t.Fatalf("left behind: %v", ents)
	}
}

type zeroReader struct{ n int64 }

func (z *zeroReader) Read(p []byte) (int, error) {
	if z.n <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > z.n {
		n = z.n
	}
	clear(p[:n])
	z.n -= n
	return int(n), nil
}

func TestStageSizeCap(t *testing.T) {
	if os.Getenv("KARYA_STAGE_BIG") == "" {
		t.Skip("writes 512 MiB; set KARYA_STAGE_BIG=1")
	}
	root := t.TempDir()
	rs := Stage(context.Background(), root, []Spec{{"f", "big"}}, errFetcher{&zeroReader{n: MaxBytes + 1}})
	if rs[0].Err == nil || !strings.Contains(rs[0].Err.Error(), "larger than") {
		t.Fatalf("%+v", rs[0])
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("left behind: %v", ents)
	}
}

func TestStagedFileModeAndContent(t *testing.T) {
	root := t.TempDir()
	rs := Stage(context.Background(), root, []Spec{{"f", "x/y.txt"}, {"f", "x/y.txt"}, {"f", "x/y.txt"}}, store(t, map[string]string{"f": "payload"}))
	want := []string{"x/y.txt", "x/y-1.txt", "x/y-2.txt"}
	for i, r := range rs {
		if r.Err != nil || r.Saved != want[i] {
			t.Fatalf("%d: %+v", i, r)
		}
		b, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(r.Saved)))
		if string(b) != "payload" {
			t.Fatalf("%s: %q", r.Saved, b)
		}
		if runtime.GOOS != "windows" {
			fi, _ := os.Stat(filepath.Join(root, filepath.FromSlash(r.Saved)))
			if fi.Mode().Perm() != 0o644 {
				t.Errorf("%s mode %v", r.Saved, fi.Mode())
			}
		}
	}
}
