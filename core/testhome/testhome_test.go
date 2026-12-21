package testhome

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsolate(t *testing.T) {
	// Not t.TempDir: the go command may still be writing its telemetry there
	// when the test ends, and a failed removal would fail the test.
	real, err := os.MkdirTemp("", "karya-start-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(real) })
	t.Setenv("HOME", real)
	t.Setenv("USERPROFILE", real)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(real, ".config"))
	for _, n := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		t.Setenv(n, os.Getenv(n)) // put back after the test
	}

	done := Isolate()
	home, err := os.UserHomeDir()
	if err != nil || home == real {
		t.Fatalf("home = %q, %v; want a temporary one", home, err)
	}
	if v, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok {
		t.Fatalf("XDG_CONFIG_HOME still leads to %q", v)
	}
	if err := os.MkdirAll(filepath.Join(home, ".karya", "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(home, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "in"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	done()
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("%s is still there after done: %v", home, err)
	}
	if _, err := os.Stat(filepath.Join(real, ".karya")); !os.IsNotExist(err) {
		t.Fatalf("the starting home was written to: %v", err)
	}
}
