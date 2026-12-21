package osfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A file is replaced over and over while others read it: no call fails and no
// reader sees half a file. (On Windows the plain os calls fail within a few
// rounds.)
func TestReplaceWhileRead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.json")
	if err := os.WriteFile(p, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	bad := make(chan error, 4)
	for range 4 {
		go func() {
			for {
				select {
				case <-stop:
					bad <- nil
					return
				default:
				}
				if b, err := ReadFile(p); err != nil || len(b) != 10 {
					bad <- errors.Join(errors.New("read "+string(b)), err)
					return
				}
				time.Sleep(200 * time.Microsecond)
			}
		}()
	}
	for i := range 300 {
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, []byte("9876543210"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Rename(tmp, p); err != nil {
			t.Fatalf("replace %d: %v", i, err)
		}
	}
	close(stop)
	for range 4 {
		if err := <-bad; err != nil {
			t.Error(err)
		}
	}
	if err := Remove(p); err != nil {
		t.Fatal(err)
	}
}

// A file that is not there is not a file in use.
func TestMissingFileFailsAtOnce(t *testing.T) {
	start := time.Now()
	if _, err := ReadFile(filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := Remove(filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if d := time.Since(start); d > Wait/2 {
		t.Fatalf("took %v", d)
	}
}
