//go:build !windows

package serve

// End-to-end on the real binaries: karya-p spawns karyad through the port
// file, against a local fake OpenAI SSE endpoint. Run: go test ./cli/serve -run E2E -v

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

// fake answers the first request of a turn with a bash call taken from the
// prompt after "RUN:", then a final text once it sees the tool result.
func fake(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		json.Unmarshal(raw, &body)
		last := body.Messages[len(body.Messages)-1]
		w.Header().Set("Content-Type", "text/event-stream")
		var d string
		if last["role"] == "tool" {
			d = `{"choices":[{"index":0,"delta":{"content":"done."}}]}`
		} else {
			content, _ := last["content"].(string)
			cmd := "echo hello"
			if i := strings.Index(content, "RUN:"); i >= 0 {
				cmd = content[i+4:]
			}
			args, _ := json.Marshal(map[string]string{"command": cmd})
			a2, _ := json.Marshal(string(args))
			d = fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"bash","arguments":%s}}]}}]}`, a2)
		}
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", d)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	bin := t.TempDir()
	for _, p := range []string{"../../cmd/karyad", "../../cmd/karya-p"} {
		out, err := exec.Command("go", "build", "-o", bin+"/", p).CombinedOutput()
		if err != nil {
			t.Fatalf("build %s: %v\n%s", p, err, out)
		}
	}
	proj, _ := filepath.EvalSymlinks(t.TempDir())
	rt := t.TempDir()
	prov := fake(t)
	env := append(os.Environ(), "KARYA_RUNTIME_DIR="+rt, "KARYA_BASE_URL="+prov.URL, "KARYA_MODEL=fake",
		"OPENAI_API_KEY=fake-local-key", "KARYA_API_KEY_ENV=OPENAI_API_KEY", "KARYAD="+bin+"/karyad")
	t.Setenv("KARYA_RUNTIME_DIR", rt)
	t.Cleanup(func() {
		if info, _, err := portfile.Read(proj); err == nil {
			syscall.Kill(info.PID, syscall.SIGTERM)
		}
	})
	p := func(args ...string) (string, string, int) {
		cmd := exec.Command(bin+"/karya-p", append([]string{"--dir", proj, "--bypass"}, args...)...)
		cmd.Env = env
		var so, se strings.Builder
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return so.String(), se.String(), code
	}

	s0 := time.Now()
	out, errOut, code := p("RUN:echo hello")
	t.Logf("first turn incl. spawn: %v", time.Since(s0))
	if code != 0 || !strings.Contains(out, "done.") || !strings.Contains(errOut, "-> bash") {
		t.Fatalf("turn1 code=%d out=%q err=%q", code, out, errOut)
	}
	id := regexp.MustCompile(`session (\S+)`).FindStringSubmatch(errOut)[1]

	if _, e, c := p("--continue", "again"); c != 0 || !strings.Contains(e, "session "+id) {
		t.Fatalf("continue code=%d err=%q", c, e)
	}
	if _, e, c := p("--resume", id, "and again"); c != 0 || !strings.Contains(e, "session "+id) {
		t.Fatalf("resume code=%d err=%q", c, e)
	}
	if _, e, c := p("--resume", "nope", "x"); c == 0 || !strings.Contains(e, "unknown session") {
		t.Fatalf("bad resume code=%d err=%q", c, e)
	}
	b, _ := os.ReadFile(filepath.Join(proj, ".karya", "sessions", id+".jsonl"))
	if n := strings.Count(string(b), "\n"); n < 12 { // 3 turns x (user, call, result, answer)
		t.Fatalf("transcript has %d lines", n)
	}

	// Cancel during a bash sleep whose child ignores TERM/HUP/INT: time from
	// cancel to done, and to the child's death (process-group kill).
	info, _, err := portfile.Read(proj)
	if err != nil {
		t.Fatal(err)
	}
	pidf := filepath.Join(t.TempDir(), "pid")
	nc, err := net.Dial("tcp", info.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	enc, dec := wire.NewEncoder(nc), wire.NewDecoder(nc)
	enc.Encode(wire.Frame{Kind: wire.KindSubmit, Token: info.Token, Seq: 1, Mode: "bypass",
		Prompt: fmt.Sprintf("RUN:(trap '' TERM HUP INT; exec sleep 60) & echo $! > %s; wait", pidf)})
	var pid int
	for dl := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(dl); time.Sleep(time.Millisecond) {
		b, _ := os.ReadFile(pidf)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if pid == 0 {
		t.Fatal("sleep never started")
	}
	c0 := time.Now()
	enc.Encode(wire.Frame{Kind: wire.KindCancel, Token: info.Token, Seq: 2})
	enc.Encode(wire.Frame{Kind: wire.KindCancel, Token: info.Token, Seq: 3}) // idempotent
	doneC := make(chan time.Duration, 1)
	go func() {
		for {
			f, err := dec.Decode()
			if err != nil {
				return
			}
			if f.Kind == wire.KindDone {
				if f.Status != wire.StatusCancelled {
					t.Errorf("done status %q", f.Status)
				}
				doneC <- time.Since(c0)
				return
			}
		}
	}()
	for procRunning(pid) && time.Since(c0) < 10*time.Second {
		time.Sleep(time.Millisecond)
	}
	gone := time.Since(c0)
	var doneAt time.Duration
	select {
	case doneAt = <-doneC:
	case <-time.After(5 * time.Second):
		t.Fatal("no done after cancel")
	}
	t.Logf("cancel: done after %v, ignoring child gone after %v", doneAt, gone)
	if gone >= 200*time.Millisecond {
		t.Fatalf("process group alive %v after cancel; bar is 200ms", gone)
	}
	// The cancelled turn is saved with its unfinished tool call marked interrupted.
	var saved []byte
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		ents, _ := filepath.Glob(filepath.Join(proj, ".karya", "sessions", "*.jsonl"))
		saved = nil
		for _, e := range ents {
			b, _ := os.ReadFile(e)
			saved = append(saved, b...)
		}
		if strings.Contains(string(saved), "interrupted") {
			return
		}
	}
	t.Fatalf("cancelled turn not saved as interrupted; transcripts:\n%s", saved)
}

// TestIdleExitAndSingleWriter: a second karyad on the same folder refuses to
// start (transcript lock), and the first exits on its own once idle.
func TestIdleExitAndSingleWriter(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	bin := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", bin+"/", "../../cmd/karyad").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	proj, _ := filepath.EvalSymlinks(t.TempDir())
	rt := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", rt)
	env := append(os.Environ(), "KARYA_RUNTIME_DIR="+rt, "HOME="+t.TempDir(), "KARYA_BASE_URL=http://127.0.0.1:1", "KARYA_MODEL=fake")
	first := exec.Command(bin+"/karyad", "--dir", proj, "--idle", "400ms")
	first.Env = env
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- first.Wait() }()
	t.Cleanup(func() { first.Process.Kill() })

	// The port file is written after the lock is taken.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, err := portfile.Read(proj); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first karyad never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	{
		second := exec.Command(bin+"/karyad", "--dir", proj, "--idle", "300ms") // exits rather than hangs if it ever won the lock
		second.Env = env
		out, err := second.CombinedOutput()
		if err != nil && strings.Contains(string(out), "already serves") {
			goto refused
		}
		t.Fatalf("second karyad was not refused: err=%v out=%s", err, out)
	}
refused:
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("idle exit err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("karyad did not exit when idle")
	}
}

// procRunning reports whether pid is still executing. A killed orphan stays
// signalable as a zombie until init reaps it, which is init's latency and not
// the kill's, so on Linux a zombie counts as dead.
func procRunning(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true // no procfs (macOS): the signal probe is all there is
	}
	// "pid (comm) state ..."; comm may itself contain parentheses.
	i := strings.LastIndexByte(string(b), ')')
	return i < 0 || i+2 >= len(b) || b[i+2] != 'Z'
}
