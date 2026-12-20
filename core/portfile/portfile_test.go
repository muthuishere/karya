package portfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteReadRemove(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	if _, _, err := Read(dir); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	p, err := Write(Info{V: 1, PID: 42, Addr: "127.0.0.1:5555", Dir: dir, Token: NewToken()})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(p)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %o", st.Mode().Perm())
		}
		st, _ = os.Stat(filepath.Dir(p))
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode %o", st.Mode().Perm())
		}
	}
	info, _, err := Read(dir + "/.")
	if err != nil || info.PID != 42 || len(info.Token) != 32 {
		t.Fatal(info, err)
	}
	if err := Remove(dir, 7); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(dir); err != nil {
		t.Fatal("removed by wrong pid")
	}
	Remove(dir, 42)
	if _, _, err := Read(dir); !errors.Is(err, ErrNotFound) {
		t.Fatal("not removed")
	}
}

func TestInsecure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits not used on windows")
	}
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	p, _ := Write(Info{V: 1, PID: 1, Addr: "127.0.0.1:1", Dir: dir})
	os.Chmod(p, 0o644)
	if _, _, err := Read(dir); !errors.Is(err, ErrInsecure) {
		t.Fatalf("got %v", err)
	}
	os.Chmod(p, 0o600)
	Write(Info{V: 1, PID: 1, Addr: "0.0.0.0:1", Dir: dir})
	if _, _, err := Read(dir); !errors.Is(err, ErrInsecure) {
		t.Fatalf("non-loopback accepted: %v", err)
	}
}

func TestDistinctDirsDistinctPaths(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	a, _ := Path(t.TempDir())
	b, _ := Path(t.TempDir())
	if a == b {
		t.Fatal("collision")
	}
}
