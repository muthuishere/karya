package ctl

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckDir(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "kd") // short: t.TempDir is near the socket path limit on macOS
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("KARYA_CTL", "")
	if d, err := CheckDir(); err != nil || !strings.Contains(d, "created when") {
		t.Fatalf("no folder yet: %q %v", d, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".karya")); err == nil {
		t.Fatal("CheckDir created the folder")
	}
	os.MkdirAll(Dir(), 0o700)
	if d, err := CheckDir(); err != nil || d != Dir() {
		t.Fatalf("usable: %q %v", d, err)
	}
	if left, _ := os.ReadDir(Dir()); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		os.Chmod(Dir(), 0o500)
		if _, err := CheckDir(); err == nil {
			t.Error("a read-only folder passed")
		}
		os.Chmod(Dir(), 0o700)
	}
	t.Setenv("HOME", filepath.Join(home, strings.Repeat("long", 30)))
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	if _, err := CheckDir(); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("long path: %v", err)
	}
	t.Setenv("KARYA_CTL", "off")
	if d, err := CheckDir(); err != nil || !strings.Contains(d, "off") {
		t.Errorf("off: %q %v", d, err)
	}
}
