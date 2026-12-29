//go:build !windows

package providers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// launcher is an agent started through a launcher, as npx starts one: it never
// answers, and its child does not end when stdin closes. Both pids go to
// $KARYA_PIDS. The sleeps are bounded, so a failing test leaves nothing for long.
const launcher = "#!/bin/sh\nsleep 60 &\necho \"$$ $!\" > \"$KARYA_PIDS.tmp\" && mv \"$KARYA_PIDS.tmp\" \"$KARYA_PIDS\"\nwait\n"

// Listing an agent's models starts it: killing Karya meanwhile must take the
// agent's whole tree with it.
func TestModelListingAgentDiesWithKarya(t *testing.T) {
	if script := os.Getenv("KARYA_LIST_HELPER"); script != "" {
		r := &Registry{LookPath: exec.LookPath}
		r.Models(context.Background(), &Provider{ID: "x", Kind: KindACP, Command: []string{script}}, nil, "", true)
		return
	}
	dir := t.TempDir()
	script, pids := filepath.Join(dir, "agent"), filepath.Join(dir, "pids")
	if err := os.WriteFile(script, []byte(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestModelListingAgentDiesWithKarya$")
	cmd.Env = append(os.Environ(), "KARYA_LIST_HELPER="+script, "KARYA_PIDS="+pids)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var tree []int
	for end := time.Now().Add(10 * time.Second); tree == nil; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(pids); err == nil {
			for _, f := range strings.Fields(string(b)) {
				n, _ := strconv.Atoi(f)
				tree = append(tree, n)
			}
		} else if time.Now().After(end) {
			t.Fatal("the agent did not start")
		}
	}
	defer func() {
		for _, pid := range tree {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	cmd.Process.Kill() // not waited for: a UI does not reap the server it released
	for end := time.Now().Add(8 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var alive []int
		for _, pid := range tree {
			if syscall.Kill(pid, 0) == nil {
				alive = append(alive, pid)
			}
		}
		if alive == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("agent processes %v of %v outlived Karya", alive, tree)
		}
	}
	cmd.Wait()
}
