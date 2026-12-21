// Package testhome keeps a test binary out of the developer's home folder: the
// usage ledger, settings and installed skills all live under HOME, and a test
// that does not set one of its own would write into the real ones.
//
// It is for TestMain only:
//
//	func TestMain(m *testing.M) {
//		done := testhome.Isolate()
//		rc := m.Run()
//		done()
//		os.Exit(rc)
//	}
package testhome

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Isolate points HOME (USERPROFILE on Windows) at a new temporary folder and
// returns what removes it. The go command's own folders stay where they were:
// a test that builds or runs gopls must not download and compile everything
// again. It exits the process when it cannot, rather than let the tests run
// on the real home.
func Isolate() (done func()) {
	names := []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}
	if out, err := exec.Command("go", append([]string{"env"}, names...)...).Output(); err == nil {
		vals := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
		for i, n := range names {
			if i < len(vals) && vals[i] != "" {
				os.Setenv(n, vals[i])
			}
		}
	}
	dir, err := os.MkdirTemp("", "karya-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testhome:", err)
		os.Exit(1)
	}
	for _, n := range []string{"HOME", "USERPROFILE"} {
		if err := os.Setenv(n, dir); err != nil {
			fmt.Fprintln(os.Stderr, "testhome:", err)
			os.Exit(1)
		}
	}
	// These would lead back to the real home.
	for _, n := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		os.Unsetenv(n)
	}
	return func() {
		// Go tools write read-only folders; make them removable first.
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
		_ = os.RemoveAll(dir)
	}
}
