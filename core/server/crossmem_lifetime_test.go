//go:build !windows

package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

// A crossmem run the engine started must not outlive Engine.Close: it would
// write into HOME (crossmem installs its skill there) after the server has
// stopped, racing whoever removes the folder or HOME next.
func TestCloseStopsBackgroundCrossmem(t *testing.T) {
	bin := t.TempDir()
	mark := filepath.Join(t.TempDir(), "late-write")
	script := "#!/bin/sh\nsleep 1\ntouch \"$KARYA_TEST_MARK\"\necho 'Sessions: 0'\n"
	if err := os.WriteFile(filepath.Join(bin, "crossmem"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KARYA_CROSSMEM", "")
	t.Setenv("KARYA_TEST_MARK", mark)
	root, home := t.TempDir(), t.TempDir()
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the startup refresh has started crossmem
	done := make(chan struct{})
	go func() { eng.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return")
	}
	time.Sleep(1500 * time.Millisecond) // past the fake crossmem's sleep
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("crossmem kept running after Close and wrote its file")
	}
}
