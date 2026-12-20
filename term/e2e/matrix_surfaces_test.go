//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

// serverPID is the pid in the folder's portfile (0 if none).
func (e *env) serverPID(dir string) int {
	portMu.Lock()
	defer portMu.Unlock()
	old, had := os.LookupEnv("KARYA_RUNTIME_DIR")
	os.Setenv("KARYA_RUNTIME_DIR", e.runtime)
	info, _, err := portfile.Read(dir)
	if had {
		os.Setenv("KARYA_RUNTIME_DIR", old)
	} else {
		os.Unsetenv("KARYA_RUNTIME_DIR")
	}
	if err != nil {
		return 0
	}
	return info.PID
}

// startServe runs `karya serve --dir dir args...` with extra env and waits
// for its portfile.
func (e *env) startServe(dir string, extra []string, args ...string) {
	t := e.t
	cmd := exec.Command(e.bin, append([]string{"serve", "--dir", dir}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.vars...), extra...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }() // reap at once, so stopServer sees it gone
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for e.serverPID(dir) != cmd.Process.Pid {
		if time.Now().After(deadline) {
			t.Fatal("karya serve never wrote its portfile")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestMatrixHarnessPrecedence checks the documented order (docs/usage.md,
// core/server/harness.go): per-session (-p --harness) > karya serve
// --harness > KARYA_HARNESS > settings.json > standard. The harness that
// built the request is read from the tools it offered. Each case has its own
// HOME and folder, as the server reads its own environment.
func TestMatrixHarnessPrecedence(t *testing.T) {
	karyaBin(t)
	cases := []struct {
		name                     string
		homeSettings, dirSetting string // settings.json "harness"
		env, serve, flag         string
		want                     string
		known                    string // a bug id when main gets this wrong
	}{
		{name: "default", want: "standard"},
		{name: "home-settings", homeSettings: "freehand", want: "freehand"},
		{name: "folder-settings", dirSetting: "codemode", want: "codemode"},
		{name: "env-beats-settings", homeSettings: "freehand", env: "codemode", want: "codemode"},
		{name: "flag-beats-env", env: "codemode", flag: "freehand", want: "freehand"},
		{name: "flag-standard-beats-env", env: "freehand", flag: "standard", want: "standard"},
		{name: "serve-beats-env", env: "freehand", serve: "codemode", want: "codemode"},
		{name: "serve-standard-beats-env", env: "freehand", serve: "standard", want: "standard", known: "serve-harness-standard-ignored"},
		{name: "flag-beats-serve", serve: "freehand", flag: "codemode", want: "codemode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newFakeAPI(t, "openai", harnessModel("standard"))
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			if tc.homeSettings != "" {
				writeFile(t, filepath.Join(e.home, ".karya", "settings.json"), fmt.Sprintf(`{"harness":%q}`, tc.homeSettings))
			}
			if tc.dirSetting != "" {
				writeFile(t, filepath.Join(dir, ".karya", "settings.json"), fmt.Sprintf(`{"harness":%q}`, tc.dirSetting))
			}
			var extra []string
			if tc.env != "" {
				extra = append(extra, "KARYA_HARNESS="+tc.env)
			}
			args := []string{"what is 1 + 1"}
			if tc.flag != "" {
				args = append([]string{"--harness", tc.flag}, args...)
			}
			if tc.serve != "" {
				e.startServe(dir, append(extra, "KARYA_MODEL=fake/m1"), "--harness", tc.serve)
				args = append([]string{"--no-spawn"}, args...)
			}
			r := e.runJSON(dir, "fake/m1", extra, args...)
			mustOK(t, r)
			got := harnessOf(api.all()[0])
			if got == tc.want {
				return
			}
			if tc.known != "" {
				knownBug(t, tc.known, "got %s, want %s (docs/usage.md: karya serve --harness beats KARYA_HARNESS; core/server/harness.go:124 ignores a server default equal to standard)", got, tc.want)
				return
			}
			t.Fatalf("harness %s, want %s", got, tc.want)
		})
	}
}

// TestMatrixThreads drives every karya thread verb, with a thread per harness.
func TestMatrixThreads(t *testing.T) {
	api := newFakeAPI(t, "openai", harnessModel("standard"))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	t.Cleanup(func() { e.stopServer(dir) })
	model := []string{"KARYA_MODEL=fake/m1"}
	thread := func(t *testing.T, args ...string) map[string]any {
		t.Helper()
		so, se, code := e.exe(dir, 60*time.Second, model, "", append([]string{"thread"}, args...)...)
		var out map[string]any
		if err := json.Unmarshal([]byte(so), &out); err != nil || code != 0 || out["ok"] != true {
			t.Fatalf("thread %v: exit %d %v\nstdout %s\nstderr %s", args, code, err, so, se)
		}
		return out
	}
	for _, h := range harnesses {
		t.Run("spawn-send-read/"+h, func(t *testing.T) {
			name := "t-" + h
			n := len(api.all())
			out := thread(t, "spawn", "--name", name, "--harness", h, "--foreground", "--json", "what is 1 + 1")
			th, _ := out["thread"].(map[string]any)
			if th["harness"] != h || th["last_reply"] != "2" || th["status"] != "idle" {
				t.Fatalf("spawn: %v", th)
			}
			calls := api.all()[n:]
			if len(calls) == 0 {
				t.Fatal("the thread made no request")
			}
			names := toolNames(calls[0])
			if got := threadHarnessOf(calls[0]); got != h {
				if h == "codemode" {
					knownBug(t, "thread-codemode-ignored", "a thread spawned with --harness codemode reports harness=codemode but its requests carry the standard sub-agent tools %v (core/server/threads.go:634 calls buildHarness, which returns nil for codemode, core/server/harness.go:147)", names)
					return
				}
				t.Fatalf("the thread's request was built by %s, want %s; tools %v", got, h, names)
			}
			out = thread(t, "send", "--foreground", "--json", name, "say kiwi")
			if th, _ := out["thread"].(map[string]any); th["turns"] != 2.0 || th["last_reply"] != "echo: say kiwi" {
				t.Fatalf("send: %v", out)
			}
			out = thread(t, "read", "--json", name)
			if o, _ := out["output"].(string); !strings.Contains(o, "say kiwi") || !strings.Contains(o, "what is 1 + 1") {
				t.Fatalf("read: %v", out["output"])
			}
		})
	}
	t.Run("list", func(t *testing.T) {
		out := thread(t, "list", "--json")
		ths, _ := out["threads"].([]any)
		if len(ths) != len(harnesses) {
			t.Fatalf("list: %v", out)
		}
	})
	t.Run("stop-idle", func(t *testing.T) {
		out := thread(t, "stop", "--json", "t-standard")
		if o, _ := out["output"].(string); !strings.Contains(o, "not running") {
			t.Fatalf("stop: %v", out)
		}
	})
	t.Run("archive", func(t *testing.T) {
		out := thread(t, "archive", "--json", "t-standard")
		if th, _ := out["thread"].(map[string]any); th["status"] != "archived" {
			t.Fatalf("archive: %v", out)
		}
		if out := thread(t, "list", "--active", "--json"); strings.Contains(fmt.Sprint(out["threads"]), "t-standard") {
			t.Fatalf("an archived thread is listed as active: %v", out)
		}
	})
	t.Run("unknown-thread-fails", func(t *testing.T) {
		so, se, code := e.exe(dir, 30*time.Second, model, "", "thread", "read", "--json", "nosuch")
		if code == 0 {
			knownBug(t, "thread-unknown-exit-0", "karya thread read --json nosuch exits 0 (stdout %q stderr %q)", so, se)
		}
	})
}

// TestMatrixMCPServer is karya mcp (thread tools over MCP stdio): the
// handshake, the tool list, a thread per harness through tools/call, and
// malformed input.
func TestMatrixMCPServer(t *testing.T) {
	api := newFakeAPI(t, "openai", harnessModel("standard"))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	t.Cleanup(func() { e.stopServer(dir) })
	c := e.startRPC([]string{"KARYA_MODEL=fake/m1"}, "mcp", "--dir", dir)
	init := c.call(1, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}, 30*time.Second)
	if res, _ := init["result"].(map[string]any); res["protocolVersion"] == nil {
		t.Fatalf("initialize: %v", init)
	}
	c.send(map[string]any{"method": "notifications/initialized"})
	list := c.call(2, "tools/list", map[string]any{}, 30*time.Second)
	b, _ := json.Marshal(list)
	for _, name := range []string{"thread_spawn", "thread_send", "thread_list", "thread_read", "thread_archive"} {
		if !strings.Contains(string(b), `"name":"`+name+`"`) {
			t.Errorf("tools/list lacks %s", name)
		}
	}
	id := 10
	for _, h := range harnesses {
		t.Run("thread_spawn/"+h, func(t *testing.T) {
			id++
			n := len(api.all())
			r := c.call(id, "tools/call", map[string]any{"name": "thread_spawn", "arguments": map[string]any{
				"prompt": "what is 1 + 1", "name": "m-" + h, "harness": h, "background": false}}, 60*time.Second)
			res, _ := r["result"].(map[string]any)
			b, _ := json.Marshal(res)
			if res["isError"] == true || !strings.Contains(string(b), "harness="+h) {
				t.Fatalf("thread_spawn: %s", b)
			}
			calls := api.all()[n:]
			if len(calls) == 0 {
				t.Fatal("the thread made no request")
			}
			if got := threadHarnessOf(calls[0]); got != h {
				if h == "codemode" {
					knownBug(t, "thread-codemode-ignored", "thread_spawn over karya mcp with harness=codemode ran with the standard sub-agent tools %v", toolNames(calls[0]))
					return
				}
				t.Fatalf("the thread's request was built by %s, want %s", got, h)
			}
		})
	}
	t.Run("thread_list", func(t *testing.T) {
		r := c.call(20, "tools/call", map[string]any{"name": "thread_list", "arguments": map[string]any{}}, 30*time.Second)
		b, _ := json.Marshal(r)
		for _, h := range harnesses {
			if !strings.Contains(string(b), "m-"+h) {
				t.Errorf("thread_list lacks m-%s: %s", h, b)
			}
		}
	})
	t.Run("malformed/parse-error", func(t *testing.T) {
		c.write("this is not json")
		if r := c.wait(nil, 10*time.Second); errCode(r) != -32700 {
			t.Fatalf("parse error reply %v", r)
		}
	})
	t.Run("malformed/unknown-method", func(t *testing.T) {
		if r := c.call(30, "no/such", map[string]any{}, 10*time.Second); errCode(r) != -32601 {
			t.Fatalf("unknown method reply %v", r)
		}
	})
	t.Run("malformed/unknown-tool", func(t *testing.T) {
		r := c.call(31, "tools/call", map[string]any{"name": "no_such_tool", "arguments": map[string]any{}}, 10*time.Second)
		if res, _ := r["result"].(map[string]any); res["isError"] != true && r["error"] == nil {
			t.Fatalf("unknown tool reply %v", r)
		}
	})
}

// acpPick answers a session/request_permission with the first option of
// kind (allow_once or reject_once).
func acpPick(kind string) func(map[string]any) any {
	return func(m map[string]any) any {
		p, _ := m["params"].(map[string]any)
		opts, _ := p["options"].([]any)
		for _, o := range opts {
			if om, _ := o.(map[string]any); om["kind"] == kind {
				return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": om["optionId"]}}
			}
		}
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
}

// TestMatrixACPAgent is karya acp under each harness (KARYA_HARNESS): a
// prompt, a permission request allowed and one rejected, and malformed input.
func TestMatrixACPAgent(t *testing.T) {
	karyaBin(t)
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			t.Parallel()
			api := newFakeAPI(t, "openai", harnessModel(h))
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			t.Cleanup(func() { e.stopServer(dir) })
			c := e.startRPC([]string{"KARYA_MODEL=fake/m1", "KARYA_HARNESS=" + h}, "acp")
			c.call(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}, 30*time.Second)
			var sid string
			for id := 2; sid == "" && id < 8; id++ { // a fresh server can be slow to come up
				r := c.call(id, "session/new", map[string]any{"cwd": dir, "mcpServers": []any{}}, 60*time.Second)
				res, _ := r["result"].(map[string]any)
				sid, _ = res["sessionId"].(string)
				if sid == "" && !strings.Contains(fmt.Sprint(r["error"]), "not ready") {
					t.Fatalf("session/new: %v", r)
				}
			}
			prompt := func(id int, text string) map[string]any {
				return c.call(id, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": text}}}, 60*time.Second)
			}
			t.Run("prompt", func(t *testing.T) {
				r := prompt(10, "what is 1 + 1")
				if res, _ := r["result"].(map[string]any); res["stopReason"] != "end_turn" {
					t.Fatalf("prompt: %v", r)
				}
				if got := harnessOf(api.all()[0]); got != h {
					t.Fatalf("request built by %s, want %s", got, h)
				}
				b, _ := json.Marshal(c.notes)
				if !strings.Contains(string(b), "agent_message_chunk") {
					t.Fatalf("no message chunk among updates: %.1000s", b)
				}
			})
			t.Run("permission/allow", func(t *testing.T) {
				c.onRequest = acpPick("allow_once")
				prompt(11, "RUN:touch acp-allowed.txt")
				if !exists(filepath.Join(dir, "acp-allowed.txt")) {
					t.Fatal("the allowed command did not run")
				}
			})
			t.Run("permission/reject", func(t *testing.T) {
				c.onRequest = acpPick("reject_once")
				prompt(12, "RUN:touch acp-rejected.txt")
				if exists(filepath.Join(dir, "acp-rejected.txt")) {
					t.Fatal("the rejected command ran")
				}
			})
			t.Run("malformed/parse-error", func(t *testing.T) {
				c.write("{not json")
				if r := c.wait(nil, 10*time.Second); errCode(r) != -32700 {
					t.Fatalf("parse error reply %v", r)
				}
			})
			t.Run("malformed/unknown-session", func(t *testing.T) {
				r := c.call(13, "session/prompt", map[string]any{"sessionId": "nosuch", "prompt": []any{map[string]any{"type": "text", "text": "x"}}}, 10*time.Second)
				if r["error"] == nil {
					t.Fatalf("prompt to an unknown session: %v", r)
				}
			})
			t.Run("malformed/unknown-method", func(t *testing.T) {
				r := c.call(14, "no/such", map[string]any{}, 10*time.Second)
				if code := errCode(r); code != -32601 {
					if code == -32603 {
						knownBug(t, "acp-method-not-found-code", "karya acp answers an unknown method with -32603 (internal error), JSON-RPC 2.0 says -32601; karya mcp gets it right (core/cli/acp/acp.go:349 returns a plain error, which acp.go:177 sends as -32603): %v", r)
						return
					}
					t.Fatalf("unknown method reply %v", r)
				}
			})
		})
	}
}
