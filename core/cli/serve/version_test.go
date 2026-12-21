package serve

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/server"
)

// The first line a server logs says which Karya wrote the log.
func TestLogStartsWithTheVersion(t *testing.T) {
	old, oldVersion := log.Writer(), server.Version
	t.Cleanup(func() { log.SetOutput(old); server.Version = oldVersion })
	server.Version = "1.2.3-test"
	dir := t.TempDir()
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "karyad.log")
	if err := run([]string{"--dir", notADir, "--log", logFile}); err == nil {
		t.Fatal("a server started on a file")
	}
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(b), "\n"); !strings.Contains(first, "1.2.3-test") {
		t.Fatalf("first line = %q", first)
	}
}
