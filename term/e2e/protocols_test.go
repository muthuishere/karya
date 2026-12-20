//go:build !windows

package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestExecProviderExample runs docs/examples/provider.js, the documented
// exec-provider skeleton (docs/exec-provider.md), as a real provider.
func TestExecProviderExample(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script, _ := filepath.Abs("../../docs/examples/provider.js")
	cfg, _ := json.Marshal(map[string]any{"provider": map[string]any{
		"js": map[string]any{"kind": "exec", "command": []string{node, script}}}})
	e := newEnv(t, string(cfg))
	dir := folder(t)
	for _, mode := range [][]string{nil, {"--bypass"}} {
		r := e.runJSON(dir, "js/mymodel", nil, append(mode, "hello exec")...)
		mustOK(t, r)
		want(t, r, "(mymodel) you said: hello exec")
	}
	r := e.runJSON(dir, "js/mymodel", nil, "-c", "second turn")
	mustOK(t, r)
	want(t, r, "you said: second turn")
}

// TestProvidersTestAndConnect: karya connect's non-interactive flags add a
// custom provider, and karya providers test checks it, in text and JSON.
func TestProvidersTestAndConnect(t *testing.T) {
	api := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "pong"} })
	e := newEnv(t, `{}`)
	dir := folder(t)
	store := filepath.Join(e.home, ".config", "karya", "providers.yaml")
	t.Run("flags-before-id", func(t *testing.T) {
		so, se, code := e.exe(dir, 30*time.Second, nil, "", "connect", "--url", api.srv.URL+"/v1", "--env", "FAKE_KEY", "--model", "m1", "early")
		if b, _ := os.ReadFile(store); code != 0 || !strings.Contains(string(b), "early") {
			t.Fatalf("connect with the flags first: exit %d, saved %v; stdout %.200q stderr %q", code, strings.Contains(string(b), "early"), so, se)
		}
	})
	t.Run("flags-without-id-fail", func(t *testing.T) {
		so, se, code := e.exe(dir, 30*time.Second, nil, "", "connect", "--url", api.srv.URL+"/v1", "--model", "m1")
		if code == 0 {
			t.Fatalf("connect with flags and no id exited 0: stdout %.200q stderr %q", so, se)
		}
	})
	t.Run("extra-args-fail", func(t *testing.T) {
		if so, se, code := e.exe(dir, 30*time.Second, nil, "", "connect", "one", "--model", "m1", "two"); code == 0 {
			t.Fatalf("connect with a stray argument exited 0: stdout %.200q stderr %q", so, se)
		}
	})
	so, se, code := e.exe(dir, 30*time.Second, nil, "", "connect", "mine", "--url", api.srv.URL+"/v1", "--env", "FAKE_KEY", "--model", "m1")
	if code != 0 {
		t.Fatalf("connect: exit %d %q %q", code, so, se)
	}
	b, _ := os.ReadFile(store)
	if !strings.Contains(string(b), "mine") || !strings.Contains(string(b), "env:FAKE_KEY") || strings.Contains(string(b), "fake-local-key") {
		t.Fatalf("providers.yaml after connect (the key must stay a reference):\n%s", b)
	}
	t.Run("test-ok-json", func(t *testing.T) {
		so, se, code := e.exe(dir, 30*time.Second, nil, "", "providers", "test", "mine/m1", "--json")
		var out map[string]any
		if err := json.Unmarshal([]byte(so), &out); err != nil || code != 0 {
			t.Fatalf("exit %d %v\nstdout %s\nstderr %s", code, err, so, se)
		}
	})
	t.Run("turn-on-connected-provider", func(t *testing.T) {
		r := e.runJSON(dir, "mine/m1", nil, "ping")
		mustOK(t, r)
		want(t, r, "pong")
	})
	t.Run("test-failure-json", func(t *testing.T) {
		so, se, code := e.exe(dir, 30*time.Second, nil, "", "providers", "test", "nosuch/m1", "--json")
		if code == 0 {
			t.Fatalf("providers test of an unknown provider exited 0: %q %q", so, se)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(so), &out); err != nil || code != 1 || out["ok"] != false || out["error"] == "" {
			t.Fatalf("providers test --json on an error: exit %d, want 1 and {\"ok\":false,\"error\":...} on stdout; stdout %q stderr %q", code, so, se)
		}
	})
}

// TestCodeCheckAndOps is karya code check / code ops: no session, no model.
func TestCodeCheckAndOps(t *testing.T) {
	e := newEnv(t, `{}`)
	dir := folder(t)
	writeFile(t, filepath.Join(dir, "good.js"), "const x = await tools.read({path: 'a'});\nx\n")
	writeFile(t, filepath.Join(dir, "bad.js"), "this is ( not js\n")
	cases := []struct {
		name  string
		args  []string
		stdin string
		code  int
		out   string
	}{
		{"good", []string{"check", "good.js", "--json"}, "", 0, `"ok": true`},
		{"bad", []string{"check", "bad.js"}, "", 1, "syntax error"},
		{"stdin", []string{"check", "-"}, "const y = 1;\ny\n", 0, ""},
		{"no-file", []string{"check", "missing.js"}, "", 2, ""},
		{"no-arg", []string{"check"}, "", 2, ""},
		{"ops", []string{"ops", "--json"}, "", 0, `"shell.run"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			so, se, code := e.exe(dir, 20*time.Second, nil, tc.stdin, append([]string{"code"}, tc.args...)...)
			if code != tc.code || !strings.Contains(so+se, tc.out) {
				t.Fatalf("exit %d (want %d) stdout %.500q stderr %.300q, want %q", code, tc.code, so, se, tc.out)
			}
		})
	}
}

// TestPrintFailurePaths: how karya -p fails, for a script that has to tell
// a usage error from a model error from success.
func TestPrintFailurePaths(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		http.Error(w, `{"error":{"message":"upstream exploded"}}`, 500)
	}))
	t.Cleanup(down.Close)
	good := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "fallback answer"} })
	cfg, _ := json.Marshal(map[string]any{
		"provider": map[string]any{
			"down": map[string]any{"baseURL": down.URL + "/v1", "key": "env:FAKE_KEY"},
			"good": good.providerJSON(),
		}})
	cfgFB, _ := json.Marshal(map[string]any{
		"provider": map[string]any{
			"down": map[string]any{"baseURL": down.URL + "/v1", "key": "env:FAKE_KEY"},
			"good": good.providerJSON(),
		},
		"fallback": map[string]any{"enabled": true, "models": []string{"good/m2"}}})

	t.Run("provider-error-no-fallback", func(t *testing.T) {
		e := newEnv(t, string(cfg))
		r := e.runJSON(folder(t), "down/m1", nil, "hi")
		if r.code == 0 || r.Status == "ok" || !strings.Contains(r.Error+r.stderr, "500") {
			t.Fatalf("exit %d status %q error %q stderr %q", r.code, r.Status, r.Error, r.stderr)
		}
	})
	t.Run("provider-error-with-fallback", func(t *testing.T) {
		e := newEnv(t, string(cfgFB))
		r := e.runJSON(folder(t), "down/m1", nil, "hi")
		mustOK(t, r)
		want(t, r, "fallback answer")
	})
	e := newEnv(t, string(cfg))
	dir := folder(t)
	usage := []struct {
		name string
		args []string
		code int
		msg  string
	}{
		{"no-prompt", []string{"-p"}, 2, "no prompt"},
		{"bad-format", []string{"-p", "--output-format", "xml", "x"}, 2, "--output-format"},
		{"bad-mode", []string{"-p", "--mode", "yolo", "x"}, 2, "unknown --mode"},
		{"bad-harness", []string{"-p", "--harness", "bogus", "x"}, 2, "unknown harness"},
		{"unknown-provider", []string{"-p", "--model", "nope/m1", "x"}, 1, "unknown provider"},
		{"resume-unknown-session", []string{"-p", "--resume", "no-such-session", "x"}, 1, "no-such-session"},
	}
	for _, tc := range usage {
		t.Run(tc.name, func(t *testing.T) {
			so, se, code := e.exe(dir, 30*time.Second, []string{"KARYA_MODEL=good/m1"}, "", append(tc.args[:1], append([]string{"--dir", dir}, tc.args[1:]...)...)...)
			if code != tc.code || !strings.Contains(so+se, tc.msg) {
				t.Fatalf("exit %d (want %d) stdout %q stderr %q, want %q", code, tc.code, so, se, tc.msg)
			}
		})
	}
}
