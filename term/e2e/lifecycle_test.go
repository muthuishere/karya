//go:build !windows

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMatrixCtl drives a real terminal UI only through karya ctl, once per
// harness (switched with /harness): status, commands, a permission prompt
// approved and one denied, Plan Mode, and a wait that times out.
func TestMatrixCtl(t *testing.T) {
	karyaBin(t)
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			t.Parallel()
			api := newFakeAPI(t, "openai", harnessModel(h))
			r := startTUI(t, configJSON(map[string]*fakeAPI{"fake": api}, nil), "fake/m1", "mx"+h[:4])
			r.must("send", "/harness "+h)
			r.must("send", "what is 1 + 1")
			r.must("wait", "idle", "--timeout", "30s")
			if s := r.state(); strings.TrimSpace(s.LastAssistant) != "2" {
				t.Fatalf("reply %q\n%s", s.LastAssistant, s.Screen)
			}
			all := api.all()
			if got := harnessOf(all[len(all)-1]); got != h {
				t.Fatalf("after /harness %s the request was built by %s", h, got)
			}
			t.Run("status", func(t *testing.T) {
				var st map[string]any
				if err := json.Unmarshal([]byte(r.must("status", "--json")), &st); err != nil || st["model"] != "fake/m1" {
					t.Fatalf("status %v %v", st, err)
				}
			})
			t.Run("commands", func(t *testing.T) {
				if out := r.must("commands"); !strings.Contains(out, "harness") {
					t.Fatalf("commands lack /harness:\n%s", out)
				}
			})
			t.Run("approve", func(t *testing.T) {
				r.must("send", "RUN:touch ctl-approved.txt")
				r.must("wait", "asking", "--timeout", "30s")
				r.must("approve")
				r.must("wait", "idle", "--timeout", "30s")
				if !exists(filepath.Join(r.dir, "ctl-approved.txt")) {
					t.Fatalf("approved command did not run\n%s", r.screen())
				}
			})
			t.Run("deny", func(t *testing.T) {
				r.must("send", "RUN:touch ctl-denied.txt")
				r.must("wait", "asking", "--timeout", "30s")
				r.must("deny")
				r.must("wait", "idle", "--timeout", "30s")
				if exists(filepath.Join(r.dir, "ctl-denied.txt")) {
					t.Fatal("denied command ran")
				}
			})
			t.Run("plan-mode", func(t *testing.T) {
				r.must("key", "shift+tab")
				if s := r.state(); s.Mode != "plan" {
					t.Fatalf("mode %q", s.Mode)
				}
				r.must("send", "RUN:touch ctl-planned.txt")
				r.must("wait", "idle", "--timeout", "30s")
				if exists(filepath.Join(r.dir, "ctl-planned.txt")) {
					t.Fatal("plan mode ran a write")
				}
				r.must("key", "shift+tab", "shift+tab") // plan -> bypass -> default
			})
			t.Run("wait-timeout", func(t *testing.T) {
				if _, _, code := r.ctl("wait", "text:never-on-screen", "--timeout", "1s"); code != 3 {
					t.Fatalf("wait timeout exit %d, want 3", code)
				}
			})
		})
	}
}

// TestCtlWithoutUI: every ctl verb fails cleanly when no UI runs in the
// folder (the socket is missing), as when KARYA_CTL=off.
func TestCtlWithoutUI(t *testing.T) {
	e := newEnv(t, `{}`)
	dir := folder(t)
	if so, se, code := e.exe(dir, 10*time.Second, nil, "", "ctl", "list", "--json"); code != 0 || (strings.TrimSpace(so) != "[]" && strings.TrimSpace(so) != "null") {
		t.Fatalf("ctl list with no UI: exit %d %q %q", code, so, se)
	}
	for _, args := range [][]string{{"status"}, {"send", "hi"}, {"read"}, {"approve"}, {"wait", "idle", "--timeout", "1s"}, {"session"}} {
		so, se, code := e.exe(dir, 10*time.Second, nil, "", append([]string{"ctl"}, args...)...)
		if code != 2 || !strings.Contains(se, "no karya UI") {
			t.Errorf("ctl %v with no UI: exit %d stdout %q stderr %q, want exit 2 naming the missing UI", args, code, so, se)
		}
	}
}

// TestServerLifecycle is the per-folder server: auto-start, --no-spawn,
// a turn that outlives its client, two clients at once, and idle exit.
func TestServerLifecycle(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		prompt, _ := userTurn(c)
		if strings.Contains(prompt, "SLOW") {
			select {
			case <-release:
			case <-time.After(30 * time.Second):
			}
			return reply{text: "slow turn finished"}
		}
		return reply{text: "echo: " + prompt}
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) }) // before the server's Close waits on the handler
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))

	t.Run("no-spawn-without-server", func(t *testing.T) {
		dir := folder(t)
		so, se, code := e.exe(dir, 20*time.Second, []string{"KARYA_MODEL=fake/m1"}, "", "-p", "--dir", dir, "--no-spawn", "hi")
		if code == 0 || e.serverPID(dir) != 0 {
			t.Fatalf("--no-spawn with no server: exit %d %q %q", code, so, se)
		}
	})
	t.Run("auto-start-and-idle-exit", func(t *testing.T) {
		dir := folder(t)
		mustOK(t, e.runJSON(dir, "fake/m1", nil, "hello"))
		pid := e.serverPID(dir)
		if pid == 0 || syscall.Kill(pid, 0) != nil {
			t.Fatalf("no server after -p (pid %d)", pid)
		}
		deadline := time.Now().Add(20 * time.Second) // KARYA_IDLE=2s
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("server %d still running 20s after its last client (KARYA_IDLE=2s)", pid)
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
	t.Run("turn-survives-killed-client", func(t *testing.T) {
		dir := folder(t)
		t.Cleanup(func() { e.stopServer(dir) })
		mustOK(t, e.runJSON(dir, "fake/m1", nil, "first")) // the server is up and the session exists
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, e.bin, "-p", "--dir", dir, "-c", "--output-format", "json", "SLOW please")
		cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for len(api.where(func(c apiCall) bool { p, _ := userTurn(c); return strings.Contains(p, "SLOW") })) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the SLOW turn never reached the model")
			}
			time.Sleep(50 * time.Millisecond)
		}
		cmd.Process.Kill() // the client dies mid-turn
		cmd.Wait()
		once.Do(func() { close(release) })
		// The server finishes the turn on its own; -c then sees it.
		deadline = time.Now().Add(20 * time.Second)
		for {
			e.exe(dir, 20*time.Second, nil, "", "export", "check.md", "--dir", dir)
			if b, _ := os.ReadFile(filepath.Join(dir, "check.md")); strings.Contains(string(b), "slow turn finished") {
				break
			}
			if time.Now().After(deadline) {
				b, _ := os.ReadFile(filepath.Join(dir, "check.md"))
				t.Fatalf("the turn did not finish after its client died; session:\n%.2000s", b)
			}
			time.Sleep(200 * time.Millisecond)
		}
		r := e.runJSON(dir, "fake/m1", nil, "-c", "after the crash")
		mustOK(t, r)
		all := api.all()
		if !strings.Contains(all[len(all)-1].allText(), "slow turn finished") {
			t.Fatal("-c after the killed client does not carry the finished turn")
		}
	})
	t.Run("two-clients-one-folder", func(t *testing.T) {
		dir := folder(t)
		t.Cleanup(func() { e.stopServer(dir) })
		mustOK(t, e.runJSON(dir, "fake/m1", nil, "warm")) // one server for both
		pid := e.serverPID(dir)
		var wg sync.WaitGroup
		outs := make([]string, 2)
		codes := make([]int, 2)
		for i, p := range []string{"client one", "client two"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				outs[i], _, codes[i] = e.exe(dir, 60*time.Second, []string{"KARYA_MODEL=fake/m1"}, "", "-p", "--dir", dir, "--output-format", "json", p)
			}()
		}
		wg.Wait()
		var a, b result
		json.Unmarshal([]byte(outs[0]), &a)
		json.Unmarshal([]byte(outs[1]), &b)
		if codes[0] != 0 || codes[1] != 0 || a.Text != "echo: client one" || b.Text != "echo: client two" {
			t.Fatalf("exits %v, texts %q %q", codes, a.Text, b.Text)
		}
		if a.Session == b.Session {
			t.Fatalf("two -p clients shared session %s", a.Session)
		}
		if got := e.serverPID(dir); got != pid {
			t.Fatalf("server pid %d became %d", pid, got)
		}
	})
}
