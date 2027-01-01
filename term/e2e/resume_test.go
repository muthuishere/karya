package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitScreen(t *testing.T, r *tuiRun, wants ...string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		s := r.screen()
		missing := ""
		for _, w := range wants {
			if !strings.Contains(s, w) {
				missing = w
			}
		}
		if missing == "" {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("screen lacks %q:\n%s", missing, s)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// karya --resume, -c and continue show the session at once, also after the
// server restarted; ctl reports it; an unknown id is an error.
func TestResumeShowsTheSessionAtStart(t *testing.T) {
	cfg := config(t, fakeHTTP(t).URL+"/v1")
	dir, _ := filepath.EvalSymlinks(tempDir(t))
	quit := func(r *tuiRun) {
		r.must("send", "/quit")
		<-r.done
		r.e.stopServer(dir) // a restart: nothing is buffered
	}

	r := startTUIIn(t, dir, cfg, "fakehttp/m1", "one", " --bypass")
	r.must("send", "RUN:echo saved-run >> ran.txt")
	r.must("wait", "idle", "--timeout", "30s")
	waitScreen(t, r, "done.")
	id := r.state().Session
	if id == "" {
		t.Fatal("no session")
	}
	quit(r)

	for _, args := range []string{" --resume " + id, " -c", " continue", " resume " + id} {
		t.Log(args)
		r = startTUIIn(t, dir, cfg, "fakehttp/m1", "again", args)
		waitScreen(t, r, "RUN:echo saved-run", "tool: bash echo saved-run", "done.", "resumed session "+id)
		if got := r.state().Session; got != id {
			t.Fatalf("%s: ctl session %q, want %q", args, got, id)
		}
		r.must("--session", id, "status")
		if st := r.state(); st.State != "idle" {
			t.Fatalf("%s: state %q", args, st.State)
		}
		quit(r)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "ran.txt")); strings.Count(string(b), "saved-run") != 1 {
		t.Fatalf("a saved tool call ran again: %q", b)
	}

	r = startTUIIn(t, dir, cfg, "fakehttp/m1", "more", " continue again-please")
	waitScreen(t, r, "tool: bash echo saved-run", "again-please")
	r.must("wait", "idle", "--timeout", "30s")
	quit(r)

	e := r.e
	for _, args := range [][]string{{"--resume", "nosuch"}, {"resume", "nosuch"}, {"contniue"}} {
		cmd := exec.Command(e.bin, args...)
		cmd.Dir, cmd.Env = dir, e.vars
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), args[len(args)-1]) {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	e.stopServer(dir)

	fresh, _ := filepath.EvalSymlinks(tempDir(t))
	r = startTUIIn(t, fresh, cfg, "fakehttp/m1", "fresh", " continue hello")
	waitScreen(t, r, "no earlier session in this folder", "hello", "done.")
}

