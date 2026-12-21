package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The file tools on the paths and files people have: a folder with spaces,
// absolute paths (C:\... on Windows), and files with CRLF line ends. An edit
// changes its own text and nothing else, and /rewind restores every byte.
func TestToolsOnRealPaths(t *testing.T) {
	dir := filepath.Join(folder(t), "my project (v2)")
	sub := filepath.Join(dir, "src files")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	crlf := filepath.Join(sub, "win notes.txt")
	const before = "first line\r\nsecond NEEDLE line\r\nthird line\r\n"
	writeFile(t, crlf, before)
	made := filepath.Join(sub, "made here.txt")

	steps := []toolCall{
		{"read", map[string]any{"path": crlf}},
		{"grep", map[string]any{"pattern": "NEEDLE", "path": sub}},
		{"glob", map[string]any{"pattern": "**/*notes.txt"}},
		{"glob", map[string]any{"pattern": "*.txt", "path": sub}},
		{"edit", map[string]any{"path": crlf, "oldString": "second NEEDLE line\nthird line", "newString": "second changed line\nthird line"}},
		{"edit", map[string]any{"path": "src files/win notes.txt", "oldString": "first", "newString": "1st"}},
		{"write", map[string]any{"path": made, "content": "made\n"}},
		{"bash", map[string]any{"command": "cd \"" + sub + "\" && echo shell-ran> \"from shell.txt\""}},
	}
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		prompt, at := userTurn(c)
		if !strings.Contains(prompt, "change things") {
			return reply{text: "ok"}
		}
		if n := len(resultsSince(c, at)); n < len(steps) {
			return reply{calls: []toolCall{steps[n]}}
		}
		return reply{text: "done."}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	first := e.runJSON(dir, "fake/m1", nil, "--bypass", "hello")
	mustOK(t, first)
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--resume", first.Session, "change things")
	mustOK(t, r)
	if len(r.ToolCalls) != len(steps) {
		t.Fatalf("%d tool calls, want %d: %+v", len(r.ToolCalls), len(steps), r.ToolCalls)
	}
	for i, c := range r.ToolCalls {
		if c.IsError {
			t.Errorf("step %d, %s %v: %s", i, c.Tool, steps[i].args, c.Output)
		}
		if i >= 1 && i <= 3 && !strings.Contains(c.Output, "win notes.txt") {
			t.Errorf("step %d, %s did not find the file: %q", i, c.Tool, c.Output)
		}
	}
	if b, _ := os.ReadFile(crlf); string(b) != "1st line\r\nsecond changed line\r\nthird line\r\n" {
		t.Errorf("the edited file: %q", b)
	}
	if b, _ := os.ReadFile(made); string(b) != "made\n" {
		t.Errorf("the written file: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(sub, "from shell.txt")); !strings.Contains(string(b), "shell-ran") {
		t.Errorf("the shell command's file: %q", b)
	}

	cmd := exec.Command(e.bin, "rewind", "1", "--resume", first.Session, "--dir", dir, "--json")
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rewind: %v %s", err, out)
	}
	if b, _ := os.ReadFile(crlf); string(b) != before {
		t.Errorf("after rewind: %q", b)
	}
	if exists(made) {
		t.Error("rewind left the file the turn made")
	}
}

// karya ask answers a one-off question without a session, as JSON.
func TestAskJSON(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply { return reply{text: "forty two"} })
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	out, errOut, code := e.exe(folder(t), 60*time.Second, nil, "", "ask", "--json", "--model", "fake/m1", "what is the answer")
	var v map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &v) != nil || !strings.Contains(out, "forty two") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
}

// Closing the terminal in the middle of a turn does not stop the turn: the
// folder's server finishes it, and karya -c shows it.
func TestTurnOutlivesTheTerminal(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "closing")
	r.must("key", "shift+tab", "shift+tab") // bypass: no prompt for the tool
	r.must("send", "RUN:"+sleep3+" && echo late> late.txt")
	r.must("wait", "working", "--timeout", "10s")
	time.Sleep(500 * time.Millisecond)
	r.pty.hangup()
	if exists(filepath.Join(r.dir, "late.txt")) {
		t.Fatal("setup: the turn was over before the terminal closed")
	}
	for deadline := time.Now().Add(20 * time.Second); !exists(filepath.Join(r.dir, "late.txt")); {
		if time.Now().After(deadline) {
			t.Fatal("the turn stopped with its terminal")
		}
		time.Sleep(100 * time.Millisecond)
	}
	p := startPTY(t, r.dir, append(append([]string{}, r.e.vars...), "KARYA_MODEL=fakehttp/m1", "TERM=xterm-256color"), r.e.bin, "-c")
	t.Cleanup(p.kill)
	for deadline := time.Now().Add(20 * time.Second); len(r.list()) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("karya -c did not open")
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.must("wait", "text:late.txt", "--timeout", "20s")
	r.must("wait", "idle", "--timeout", "20s")
	if s := r.state(); !strings.Contains(s.LastAssistant, "done.") {
		t.Fatalf("the reopened session ends with %q\n%s", s.LastAssistant, s.Screen)
	}
}

// The screen follows the window's size, both ways, and keeps working.
func TestResizeTerminal(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "resizing")
	if r.pty.resize == nil {
		t.Skip("script(1) cannot resize its terminal")
	}
	r.must("send", "hello there")
	r.must("wait", "idle", "--timeout", "30s")
	width := func() (w int) {
		for _, l := range strings.Split(r.state().Screen, "\n") {
			if strings.Contains(l, "┃") && strings.Contains(l, "asks first") {
				w = len([]rune(l))
			}
		}
		return w
	}
	for _, cols := range []int{60, 160, 100} {
		r.pty.resize(cols, 30)
		deadline := time.Now().Add(5 * time.Second)
		for w := width(); w > cols || w < cols-10; w = width() {
			if time.Now().After(deadline) {
				t.Fatalf("at %d columns the input box is %d wide:\n%s", cols, w, r.screen())
			}
			time.Sleep(50 * time.Millisecond)
		}
		if s := r.state(); !strings.Contains(s.Screen, "hello there") {
			t.Fatalf("at %d columns:\n%s", cols, s.Screen)
		}
	}
}

// Freehand cannot run on Windows; it says so, and names what does.
func TestFreehandOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("freehand runs here")
	}
	e := newEnv(t, config(t, fakeHTTP(t).URL+"/v1"))
	out, errOut, code := e.exe(folder(t), 60*time.Second, []string{"KARYA_MODEL=fakehttp/m1"}, "", "-p", "--harness", "freehand", "hi")
	if all := out + errOut; code == 0 || !strings.Contains(all, "Windows does not have") || !strings.Contains(all, "/harness standard or codemode") {
		t.Fatalf("exit %d: %s", code, all)
	}
}

// cmd.exe can miss a label in a file with LF line ends, and users download
// install.cmd as it is stored in the repository.
func TestInstallCmdIsCRLF(t *testing.T) {
	b, err := os.ReadFile("../../install.cmd")
	if err != nil {
		t.Skip("install.cmd is not here:", err)
	}
	if n, crlf := bytes.Count(b, []byte("\n")), bytes.Count(b, []byte("\r\n")); n == 0 || n != crlf {
		t.Errorf("%d of %d lines end in CRLF", crlf, n)
	}
}
