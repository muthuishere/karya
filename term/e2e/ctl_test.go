//go:build !windows

package e2e

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tuiRun is an interactive karya UI under a pseudo-terminal (script(1)),
// driven only through `karya ctl`.
type tuiRun struct {
	t    *testing.T
	e    *env
	dir  string
	cmd  *exec.Cmd
	keys io.Writer // the terminal's keyboard, for what ctl cannot send (pastes)
	done chan struct{}
}

// startTUI runs `karya -n name` in a fresh folder. HOME is short: a unix
// socket path must fit in about 100 bytes.
func startTUI(t *testing.T, config, model, name string, extraEnv ...string) *tuiRun {
	return startTUIArgs(t, config, model, name, "", extraEnv...)
}

// startTUIArgs is startTUI with extra karya flags (a leading space each).
func startTUIArgs(t *testing.T, config, model, name, args string, extraEnv ...string) *tuiRun {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	return startTUIIn(t, dir, config, model, name, args, extraEnv...)
}

// startTUIIn is startTUIArgs in the folder dir.
func startTUIIn(t *testing.T, dir, config, model, name, args string, extraEnv ...string) *tuiRun {
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("script(1) is needed for a pseudo-terminal")
	}
	e := newEnv(t, config)
	home, err := os.MkdirTemp("/tmp", "kc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(filepath.Join(home, ".karya", "karya.json"), []byte(config), 0o600)
	e.home = home
	for i, v := range e.vars {
		if strings.HasPrefix(v, "HOME=") {
			e.vars[i] = "HOME=" + home
		}
	}
	t.Cleanup(func() { e.stopServer(dir) })
	inner := "stty rows 40 cols 120; exec " + e.bin + " -n " + name + args
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("script", "-q", "/dev/null", "sh", "-c", inner)
	} else {
		cmd = exec.Command("script", "-qfec", inner, "/dev/null")
	}
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL="+model, "TERM=xterm-256color")
	cmd.Env = append(cmd.Env, extraEnv...)
	stdin, _ := cmd.StdinPipe() // held open: the terminal never sees EOF
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := &tuiRun{t: t, e: e, dir: dir, cmd: cmd, keys: stdin, done: make(chan struct{})}
	go func() { cmd.Wait(); close(r.done) }()
	t.Cleanup(func() {
		stdin.Close()
		cmd.Process.Kill()
		<-r.done
	})
	if len(extraEnv) > 0 {
		return r // the caller checks for itself
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if out, _, _ := r.ctl("list", "--json"); strings.Contains(out, dir) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("the UI never registered its control socket")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// listOut is `karya ctl list --json` (empty on error).
func (r *tuiRun) listOut() string { out, _, _ := r.ctl("list", "--json"); return out }

// waitQueued polls until the UI's queue holds n prompts.
func (r *tuiRun) waitQueued(n int) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(r.state().Queue) != n {
		if time.Now().After(deadline) {
			r.t.Fatalf("queue never held %d prompt(s): %+v", n, r.state().Queue)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitList polls `ctl list` until it shows want.
func (r *tuiRun) waitList(want string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if out, _, _ := r.ctl("list"); strings.Contains(out, want) {
			return
		}
		if time.Now().After(deadline) {
			out, _, _ := r.ctl("list")
			r.t.Fatalf("ctl list never showed %q:\n%s", want, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ctl runs `karya ctl args...` in the UI's folder.
func (r *tuiRun) ctl(args ...string) (string, string, int) {
	cmd := exec.Command(r.e.bin, append([]string{"ctl"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = r.e.vars
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	return so.String(), se.String(), code
}

func (r *tuiRun) must(args ...string) string {
	r.t.Helper()
	out, errOut, code := r.ctl(args...)
	if code != 0 {
		r.t.Fatalf("ctl %v: exit %d: %s%s\nscreen:\n%s", args, code, errOut, out, r.screen())
	}
	return out
}

func (r *tuiRun) screen() string { out, _, _ := r.ctl("read", "--lines", "40"); return out }

type ctlState struct {
	State, Input, Menu, Session, Mode string
	SessionName                       string `json:"session_name"`
	LastAssistant                     string `json:"last_assistant"`
	Screen                            string
	Queue                             []string
}

func (r *tuiRun) state() ctlState {
	r.t.Helper()
	var s ctlState
	if err := json.Unmarshal([]byte(r.must("read", "--json")), &s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

type ctlMenu struct {
	Kind, Title string
	Items       []string
	Selected    int
	Loading     bool
}

func (r *tuiRun) menu() ctlMenu {
	r.t.Helper()
	var m ctlMenu
	if err := json.Unmarshal([]byte(r.must("menu", "--json")), &m); err != nil {
		r.t.Fatal(err)
	}
	return m
}

// TestCtlDrivesTUI drives a real UI against the fake HTTP model only
// through `karya ctl`: a prompt and its reply, session targeting, the model
// picker, a permission prompt, the input box, then quit.
func TestCtlDrivesTUI(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "ctlrun")

	// A prompt and its reply.
	r.must("send", "hello there")
	r.must("wait", "idle", "--timeout", "30s")
	s := r.state()
	if s.LastAssistant != "done." || !strings.Contains(s.Screen, "hello there") {
		t.Fatalf("reply %q screen:\n%s", s.LastAssistant, s.Screen)
	}
	var msgs []struct{ Role, Text string }
	json.Unmarshal([]byte(r.must("session", "--json")), &msgs)
	if len(msgs) != 2 || msgs[0].Text != "hello there" || msgs[1].Role != "assistant" {
		t.Fatalf("session %+v", msgs)
	}

	// Target by session name and by id prefix, from another folder.
	r.must("wait", "text:ctlrun", "--timeout", "10s") // the name shows once the session is known
	r.waitList("ctlrun")                              // the registry catches up every 500 ms
	s = r.state()
	if s.Session == "" || s.SessionName != "ctlrun" {
		t.Fatalf("session %q name %q", s.Session, s.SessionName)
	}
	for _, sel := range []string{"ctlrun", "ctl", s.Session[:6]} {
		cmd := exec.Command(r.e.bin, "ctl", "--session", sel, "status", "--json")
		cmd.Dir = os.TempDir()
		cmd.Env = r.e.vars
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), s.Session) {
			t.Fatalf("--session %s: %v %s", sel, err, out)
		}
	}
	if _, errOut, code := r.ctl("--session", "nosuch", "status"); code != 2 || !strings.Contains(errOut, "nosuch") {
		t.Fatalf("unknown session: exit %d %s", code, errOut)
	}
	list := r.must("list")
	if !strings.Contains(list, "ctlrun") || !strings.Contains(list, s.Session) {
		t.Fatalf("list lacks name or id:\n%s", list)
	}

	// The model picker: open, list, select.
	r.must("send", "/models")
	r.must("wait", "menu", "--timeout", "15s")
	m := r.menu()
	if m.Kind != "picker" || len(m.Items) == 0 {
		t.Fatalf("menu %+v", m)
	}
	found := false
	for _, it := range m.Items {
		found = found || strings.Contains(it, "m1")
	}
	if !found {
		t.Fatalf("model picker lacks m1: %+v", m)
	}
	r.must("select", "m1")
	if m := r.menu(); m.Kind != "none" {
		t.Fatalf("picker still open: %+v", m)
	}

	// A permission prompt, approved.
	r.must("send", "RUN:touch approved.txt")
	r.must("wait", "asking", "--timeout", "30s")
	if m := r.menu(); m.Kind != "prompt" || len(m.Items) < 2 {
		t.Fatalf("prompt menu %+v", m)
	}
	r.must("approve")
	r.must("wait", "idle", "--timeout", "30s")
	if _, err := os.Stat(filepath.Join(r.dir, "approved.txt")); err != nil {
		t.Fatalf("approved command did not run: %v\n%s", err, r.screen())
	}
	r.must("send", "RUN:touch denied.txt")
	r.must("wait", "asking", "--timeout", "30s")
	r.must("deny")
	r.must("wait", "idle", "--timeout", "30s")
	if _, err := os.Stat(filepath.Join(r.dir, "denied.txt")); err == nil {
		t.Fatal("denied command ran")
	}

	// Queued input: a slow tool keeps the turn working; a second prompt queues.
	r.must("key", "shift+tab", "shift+tab") // default -> plan -> bypass: no prompt for the tool
	r.must("send", "RUN:sleep 3")
	r.must("wait", "working", "--timeout", "10s")
	r.must("send", "--queue", "queued one")
	r.waitQueued(1) // the queue shows it once the server has taken it
	r.must("wait", "queue-empty", "--timeout", "30s")
	r.must("wait", "idle", "--timeout", "30s")
	if out := r.must("session"); !strings.Contains(out, "queued one") {
		t.Fatalf("queued prompt missing from session:\n%s", out)
	}
	r.must("key", "shift+tab")
	if _, errOut, code := r.ctl("send", "--queue", "nothing running"); code != 1 || !strings.Contains(errOut, "idle") {
		t.Fatalf("--queue when idle: exit %d %s", code, errOut)
	}

	// A rename and a new session keep the registry current.
	r.must("send", "/name renamed")
	r.waitList("renamed")
	if out, errOut, code := r.ctl("--session", "renamed", "status"); code != 0 {
		t.Fatalf("--session renamed: %s%s", out, errOut)
	}
	old := r.state().Session
	r.must("send", "/clear skip")
	r.must("send", "fresh start")
	r.must("wait", "idle", "--timeout", "30s")
	if s := r.state(); s.Session == "" || s.Session == old {
		t.Fatalf("session after /clear: %q (was %q)", s.Session, old)
	} else {
		r.waitList(s.Session)
	}

	// Typed text is in the input box, visibly.
	r.must("type", "draft for later")
	s = r.state()
	if s.Input != "draft for later" || !strings.Contains(s.Screen, "draft for later") {
		t.Fatalf("input %q screen:\n%s", s.Input, s.Screen)
	}
	r.must(append([]string{"key"}, strings.Fields(strings.Repeat("backspace ", len("draft for later")))...)...)
	if s := r.state(); s.Input != "" {
		t.Fatalf("input %q after backspaces", s.Input)
	}

	// shift+tab cycles default -> plan -> bypass -> default.
	r.must("key", "shift+tab")
	if s := r.state(); s.Mode != "plan" {
		t.Fatalf("mode %q after first shift+tab", s.Mode)
	}
	r.must("key", "shift+tab")
	if s := r.state(); s.Mode != "bypass" {
		t.Fatalf("mode %q after second shift+tab", s.Mode)
	}
	r.must("key", "shift+tab")
	if s := r.state(); s.Mode != "default" {
		t.Fatalf("mode %q after third shift+tab", s.Mode)
	}

	// Every picker opens, lists items, and closes with esc.
	var cmds []struct{ Name string }
	json.Unmarshal([]byte(r.must("commands", "--json")), &cmds)
	if len(cmds) < 10 {
		t.Fatalf("commands %+v", cmds)
	}
	for _, open := range [][]string{
		{"send", "/models"}, {"send", "/provider"}, {"send", "/theme"}, {"send", "/usage"},
		{"send", "/context"}, {"send", "/skills"}, {"send", "/mcp"}, {"send", "/tools"}, {"key", "ctrl+p"},
	} {
		r.must(open...)
		r.must("wait", "menu", "--timeout", "15s")
		if m := r.menu(); m.Kind != "picker" || m.Title == "" {
			t.Fatalf("%v: menu %+v", open, m)
		}
		r.must("key", "esc")
		if m := r.menu(); m.Kind != "none" {
			t.Fatalf("%v: still open after esc: %+v", open, m)
		}
	}

	// Quit: the socket and the registry entry go away.
	var entries []struct{ PID int }
	json.Unmarshal([]byte(r.must("list", "--json")), &entries)
	if len(entries) != 1 {
		t.Fatalf("list %+v", entries)
	}
	prefix := filepath.Join(r.e.home, ".karya", "run", "ui-"+strconv.Itoa(entries[0].PID)+".")
	r.must("key", "ctrl+c")
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the UI did not quit")
	}
	if left, _ := filepath.Glob(prefix + "*"); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// TestCtlOff: KARYA_CTL=off starts the UI with no socket.
func TestCtlOff(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "off", "KARYA_CTL=off")
	time.Sleep(3 * time.Second) // long past the 0.1-2 s a socket takes to appear
	select {
	case <-r.done:
		t.Fatal("the UI exited")
	default:
	}
	if left, _ := filepath.Glob(filepath.Join(r.e.home, ".karya", "run", "ui-*")); len(left) > 0 {
		t.Fatalf("socket with KARYA_CTL=off: %v", left)
	}
}
