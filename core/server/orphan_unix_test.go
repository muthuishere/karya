//go:build !windows

package server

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

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

// The fake agent leaves a child behind that has left its process group and
// still holds its stderr.
func init() {
	if os.Getenv("KARYA_FAKE_ACP_ESCAPE") != "" {
		c := exec.Command("sleep", "12")
		c.Stderr = os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		c.Start()
	}
}

// Such a child must not hold up the end of a failed turn.
func TestACPFailedTurnEndsDespiteAnEscapedChild(t *testing.T) {
	r := newACPRig(t, "KARYA_FAKE_ACP_ESCAPE=1")
	start := time.Now()
	r.turn("WORKFAIL please")
	if d := time.Since(start); d > 9*time.Second {
		t.Fatalf("the failed turn ended after %s, with the child", d)
	}
}

// Ending a session's agent ends what its launcher started.
func TestClosingAgentEndsItsTree(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	dir, root := t.TempDir(), t.TempDir()
	script, pids := filepath.Join(dir, "agent"), filepath.Join(dir, "pids")
	body := "#!/bin/sh\nsleep 60 </dev/null >/dev/null 2>&1 &\necho $! > \"$KARYA_PIDS\"\nKARYA_FAKE_ACP=1 \"" + os.Args[0] + "\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	defer st.Close()
	eng, err := NewToolnexus(context.Background(), root, Provider{ACP: []string{script}, ACPEnv: []string{"KARYA_PIDS=" + pids}, Model: "default"},
		loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, err := eng.client(context.Background(), "s", ModeBypass); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pids)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		t.Fatal(err, string(b))
	}
	defer syscall.Kill(pid, syscall.SIGKILL)
	eng.dropClient("s")
	for end := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the launcher's child %d outlived its agent", pid)
		}
	}
}

// A turn's agent, started through a launcher, must end with a killed server.
func TestTurnAgentDiesWithKarya(t *testing.T) {
	if script := os.Getenv("KARYA_TURN_HELPER"); script != "" {
		root := t.TempDir()
		st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
		eng, err := NewToolnexus(context.Background(), root, Provider{ACP: []string{script}, Model: "default"},
			loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
		if err != nil {
			t.Fatal(err)
		}
		eng.client(context.Background(), "s", ModeBypass) // blocks: the agent never answers
		return
	}
	dir := t.TempDir()
	script, pids := filepath.Join(dir, "agent"), filepath.Join(dir, "pids")
	launcher := "#!/bin/sh\nsleep 60 &\necho \"$$ $!\" > \"$KARYA_PIDS.tmp\" && mv \"$KARYA_PIDS.tmp\" \"$KARYA_PIDS\"\nwait\n"
	if err := os.WriteFile(script, []byte(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestTurnAgentDiesWithKarya$")
	cmd.Env = append(os.Environ(), "KARYA_TURN_HELPER="+script, "KARYA_PIDS="+pids, "KARYA_WEB=off", "KARYA_MCP=off")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var tree []int
	for end := time.Now().Add(20 * time.Second); tree == nil; time.Sleep(20 * time.Millisecond) {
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
	cmd.Process.Kill()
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
