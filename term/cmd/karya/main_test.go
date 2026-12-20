//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

func TestPrintMode(t *testing.T) {
	rest, ok := printMode([]string{"--bypass", "-p", "hi"})
	if !ok || strings.Join(rest, " ") != "--bypass hi" {
		t.Fatalf("got %v %v", rest, ok)
	}
	if _, ok := printMode([]string{"--", "-p"}); ok {
		t.Fatal("-p after -- is prompt text")
	}
}

// TestClientCrashKeepsTurn: the single binary starts its own server, the
// client is SIGKILLed mid-turn, and the turn still finishes and is saved.
func TestClientCrashKeepsTurn(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	var hits atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body struct{ Messages []map[string]any }
		json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		d := `{"choices":[{"index":0,"delta":{"content":"finished-after-crash"}}]}`
		if body.Messages[len(body.Messages)-1]["role"] != "tool" {
			args, _ := json.Marshal(`{"command":"sleep 2"}`)
			d = fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"bash","arguments":%s}}]}}]}`, args)
		}
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", d)
	}))
	defer llm.Close()

	bin := filepath.Join(t.TempDir(), "karya")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Not t.TempDir: the server is still writing .karya for a moment after
	// it is told to stop (see acp_test.go).
	proj, err := os.MkdirTemp("", "karya-crash-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(proj) })
	proj, _ = filepath.EvalSymlinks(proj)
	rt := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", rt)
	cmd := exec.Command(bin, "-p", "--dir", proj, "--bypass", "go")
	cmd.Env = append(os.Environ(), "KARYA_RUNTIME_DIR="+rt, "KARYA_BASE_URL="+llm.URL, "KARYA_MODEL=fake",
		"OPENAI_API_KEY=fake-local-key", "KARYA_API_KEY_ENV=OPENAI_API_KEY", "HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if info, _, err := portfile.Read(proj); err == nil {
			syscall.Kill(info.PID, syscall.SIGTERM)
		}
	})
	// Kill only once the server has the turn: a request reached the LLM.
	for i := 0; i < 300 && hits.Load() == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if hits.Load() == 0 {
		t.Fatal("turn never reached the LLM")
	}
	cmd.Process.Kill()
	cmd.Wait()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		files, _ := filepath.Glob(filepath.Join(proj, ".karya", "sessions", "*.jsonl"))
		for _, f := range files {
			if b, _ := os.ReadFile(f); strings.Contains(string(b), "finished-after-crash") {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("turn did not finish after the client was killed")
}
