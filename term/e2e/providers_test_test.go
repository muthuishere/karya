//go:build !windows

package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// authFake is an OpenAI-style server that wants Authorization: Bearer
// fake-token-123 and records the X-Team header and max_tokens it was sent.
type authFake struct {
	*httptest.Server
	mu     sync.Mutex
	team   string
	maxTok any
}

func newAuthFake(t *testing.T) *authFake {
	f := &authFake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-token-123" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"bad key"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Write([]byte(`{"data":[{"id":"m1","context_length":32000},{"id":"m2"}]}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.team, f.maxTok = r.Header.Get("X-Team"), body["max_tokens"]
			f.mu.Unlock()
			w.Write([]byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"p"},"finish_reason":"length"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestProvidersTest(t *testing.T) {
	f := newAuthFake(t)
	e := newEnv(t, `{"provider":{"mybox":{"baseURL":"`+f.URL+`/v1","key":"env:MYBOX_TOKEN","headers":{"X-Team":"acme"},"defaultModel":"m1"}}}`)
	probe := func(token string, args ...string) (string, int) {
		cmd := exec.Command(e.bin, append([]string{"providers", "test"}, args...)...)
		cmd.Env = append(append([]string{}, e.vars...), "MYBOX_TOKEN="+token)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return string(out), code
	}

	out, code := probe("fake-token-123", "mybox/m1", "--json")
	if code != 0 {
		t.Fatalf("good token: exit %d: %s", code, out)
	}
	var r struct {
		Status string `json:"status"`
		Models int    `json:"models"`
		Window int    `json:"window"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.Status != "ok" || r.Models != 2 || r.Window != 32000 {
		t.Fatalf("good token json: %v %+v\n%s", err, r, out)
	}
	f.mu.Lock()
	team, maxTok := f.team, f.maxTok
	f.mu.Unlock()
	if team != "acme" {
		t.Errorf("X-Team header = %q, want acme", team)
	}
	if maxTok != float64(1) {
		t.Errorf("max_tokens = %v, want 1", maxTok)
	}
	if out, code = probe("fake-token-123", "mybox"); code != 0 || !strings.Contains(out, "status: ok") {
		t.Errorf("text output: exit %d\n%s", code, out)
	}

	out, code = probe("fake-wrong-456", "mybox/m1")
	if code != 1 {
		t.Fatalf("wrong token: exit %d, want 1: %s", code, out)
	}
	if !strings.Contains(out, "env:MYBOX_TOKEN") || !strings.Contains(out, "rejected the key") {
		t.Errorf("wrong token message does not name the key reference: %s", out)
	}
	if strings.Contains(out, "fake-wrong-456") || strings.Contains(out, "fake-token-123") {
		t.Errorf("output holds a key value: %s", out)
	}

	if _, code = probe("fake-token-123"); code != 2 {
		t.Errorf("no id: exit %d, want 2", code)
	}
	if out, code = probe("fake-token-123", "claude"); code != 2 || !strings.Contains(out, "not an http provider") {
		t.Errorf("acp provider: exit %d, want 2: %s", code, out)
	}
}
