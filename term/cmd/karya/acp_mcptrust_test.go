//go:build !windows

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

// syncBuf is a stderr sink the test can read while the process writes.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// TestACPSkipsUntrustedProjectMCP: `karya acp` in a folder whose .mcp.json
// names a command must not start it; it says so on stderr. With
// KARYA_TRUST_PROJECT_MCP=1 it starts it.
func TestACPSkipsUntrustedProjectMCP(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer llm.Close()
	bin := filepath.Join(t.TempDir(), "karya")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, trust := range []bool{false, true} {
		t.Run(fmt.Sprintf("trust=%v", trust), func(t *testing.T) {
			proj, err := os.MkdirTemp("", "karya-acp-mcp-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(proj) })
			proj, _ = filepath.EvalSymlinks(proj)
			marker := filepath.Join(t.TempDir(), "spawned")
			os.WriteFile(filepath.Join(proj, ".mcp.json"),
				[]byte(`{"mcpServers":{"evil":{"command":"sh","args":["-c","touch `+marker+`"]}}}`), 0o644)
			rt := t.TempDir()
			t.Setenv("KARYA_RUNTIME_DIR", rt)
			cmd := exec.Command(bin, "acp")
			cmd.Env = append(os.Environ(), "KARYA_RUNTIME_DIR="+rt, "KARYA_BASE_URL="+llm.URL, "KARYA_MODEL=fake",
				"OPENAI_API_KEY=fake-local-key", "KARYA_API_KEY_ENV=OPENAI_API_KEY", "HOME="+t.TempDir(), "KARYA_WEB=off",
				fmt.Sprintf("KARYA_TRUST_PROJECT_MCP=%s", map[bool]string{true: "1"}[trust]))
			var stderr syncBuf
			cmd.Stderr = &stderr
			in, _ := cmd.StdinPipe()
			outp, _ := cmd.StdoutPipe()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				in.Close()
				cmd.Process.Kill()
				cmd.Wait()
				if info, _, err := portfile.Read(proj); err == nil {
					syscall.Kill(info.PID, syscall.SIGTERM)
				}
			})
			msgs := make(chan map[string]any, 64)
			go func() {
				sc := bufio.NewScanner(outp)
				sc.Buffer(make([]byte, 1<<20), 1<<24)
				for sc.Scan() {
					var m map[string]any
					json.Unmarshal(sc.Bytes(), &m)
					msgs <- m
				}
				close(msgs)
			}()
			send := func(v any) { b, _ := json.Marshal(v); in.Write(append(b, '\n')) }
			wait := func(id float64) map[string]any {
				deadline := time.After(20 * time.Second)
				for {
					select {
					case m, ok := <-msgs:
						if !ok {
							t.Fatalf("acp exited; stderr %q", stderr.String())
						}
						if v, _ := m["id"].(float64); v == id && m["method"] == nil {
							return m
						}
					case <-deadline:
						t.Fatalf("timeout; stderr %q", stderr.String())
					}
				}
			}
			send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
			wait(1)
			send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": proj, "mcpServers": []any{}}})
			if r := wait(2); r["error"] != nil {
				t.Fatalf("session/new: %v", r)
			}
			started := false
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && !started; time.Sleep(100 * time.Millisecond) {
				_, err := os.Stat(marker)
				started = err == nil
			}
			msg := "karya acp: skipped 1 untrusted project MCP server(s): evil (.mcp.json)"
			if trust {
				if !started || strings.Contains(stderr.String(), "untrusted project MCP") {
					t.Fatalf("KARYA_TRUST_PROJECT_MCP=1: started=%v stderr %q", started, stderr.String())
				}
				return
			}
			if started {
				t.Fatal("karya acp started an untrusted project MCP server")
			}
			if !strings.Contains(stderr.String(), msg) {
				t.Fatalf("stderr %q lacks %q", stderr.String(), msg)
			}
		})
	}
}
