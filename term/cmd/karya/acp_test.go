//go:build !windows

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

// TestACP drives `karya acp` like an editor: initialize, session/new,
// session/prompt; the model runs bash, which in default mode comes back as
// session/request_permission; we allow it and the turn ends with end_turn.
func TestACP(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct{ Messages []map[string]any }
		json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		d := `{"choices":[{"index":0,"delta":{"content":"all done"}}]}`
		if body.Messages[len(body.Messages)-1]["role"] != "tool" {
			args, _ := json.Marshal(`{"command":"echo acp-ran"}`)
			d = fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"bash","arguments":%s}}]}}]}`, args)
		}
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", d)
	}))
	defer llm.Close()
	bin := filepath.Join(t.TempDir(), "karya")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// Not t.TempDir: the server this starts is still writing .karya for a
	// moment after it is told to stop, and TempDir fails the test when its
	// folder cannot be removed at once.
	proj, err := os.MkdirTemp("", "karya-acp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(proj) })
	proj, _ = filepath.EvalSymlinks(proj)
	rt := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", rt)
	cmd := exec.Command(bin, "acp")
	cmd.Env = append(os.Environ(), "KARYA_RUNTIME_DIR="+rt, "KARYA_BASE_URL="+llm.URL, "KARYA_MODEL=fake",
		"OPENAI_API_KEY=fake-local-key", "KARYA_API_KEY_ENV=OPENAI_API_KEY", "HOME="+t.TempDir(), "KARYA_WEB=off")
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
	wait := func(pred func(map[string]any) bool) map[string]any {
		deadline := time.After(20 * time.Second)
		for {
			select {
			case m, ok := <-msgs:
				if !ok {
					t.Fatal("acp exited")
				}
				if pred(m) {
					return m
				}
				if m["method"] == "session/request_permission" {
					asked++
					send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{
						"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}}})
				}
				if m["method"] == "session/update" {
					u := m["params"].(map[string]any)["update"].(map[string]any)
					seen = append(seen, fmt.Sprint(u["sessionUpdate"]))
				}
			case <-deadline:
				t.Fatalf("timeout; seen %v", seen)
			}
		}
	}
	isID := func(id float64) func(map[string]any) bool {
		return func(m map[string]any) bool { v, _ := m["id"].(float64); return v == id && m["method"] == nil }
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	if r := wait(isID(1)); r["result"].(map[string]any)["protocolVersion"].(float64) != 1 {
		t.Fatalf("initialize %v", r)
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": proj, "mcpServers": []any{}}})
	sid := wait(isID(2))["result"].(map[string]any)["sessionId"].(string)
	send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "run it"}}}})
	r := wait(isID(3))
	if r["error"] != nil || r["result"].(map[string]any)["stopReason"] != "end_turn" {
		t.Fatalf("prompt result %v (seen %v)", r, seen)
	}
	if asked != 1 {
		t.Fatalf("permission requests = %d, want 1 (default mode asks before bash)", asked)
	}
	got := strings.Join(seen, ",")
	for _, w := range []string{"tool_call", "tool_call_update", "agent_message_chunk"} {
		if !strings.Contains(got, w) {
			t.Fatalf("missing %s in %s", w, got)
		}
	}
}

var (
	seen  []string
	asked int
)
