//go:build !windows

package server

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// With no timeout of its own, a $ command must still die with the script: at
// its timeout_ms, and when the turn is cancelled.
func TestCodeModeShellProcessDiesWithTheScript(t *testing.T) {
	for name, cancelled := range map[string]bool{"timeout_ms": false, "cancelled turn": true} {
		t.Run(name, func(t *testing.T) {
			e, _ := cmEngine(t, nil)
			ctx, cs := cmTurn(t, e, "s1", bypass())
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			pidfile := filepath.Join(t.TempDir(), "pid")
			timeout := 2 * time.Second
			if cancelled {
				timeout = 0
				go func() {
					for i := 0; i < 500; i++ {
						if b, _ := os.ReadFile(pidfile); strings.HasSuffix(string(b), "\n") {
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
					cancel()
				}()
			}
			if _, err := e.runREPL(ctx, cs, "call-x", "await $`sleep 60 & echo $! > ${"+strconv.Quote(pidfile)+"}; wait`", false, timeout); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(pidfile)
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			for end := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the command outlived the script")
				}
			}
		})
	}
}
