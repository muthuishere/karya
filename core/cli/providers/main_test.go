package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeLocal is an OpenAI-style server that takes no key, with one model.
func fakeLocal(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"team/small"}]}`)
		case "/v1/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func testProvider(t *testing.T, yaml string) (int, Result) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("KARYA_NO_SEC", "1")
	t.Chdir(t.TempDir())
	dir := filepath.Join(home, ".config", "karya")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	code := run([]string{"test", "local/team/small", "--json"}, &out, &errw)
	var r Result
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("output %q, stderr %q: %v", out.String(), errw.String(), err)
	}
	return code, r
}

// A local server that needs no key passes, as it does in a session (#19).
func TestNoKeyProviderPasses(t *testing.T) {
	code, r := testProvider(t, "providers:\n  local:\n    baseURL: "+fakeLocal(t)+"\n    noKey: true\n")
	if code != 0 || !r.OK || r.Status != "ok" || r.Models != 1 || r.Model != "team/small" {
		t.Fatalf("exit %d, %+v", code, r)
	}
}

// Without noKey, a provider with no key still fails: a session would too.
func TestMissingKeyStillFails(t *testing.T) {
	code, r := testProvider(t, "providers:\n  local:\n    baseURL: "+fakeLocal(t)+"\n    key: env:KARYA_TEST_UNSET_KEY\n")
	if code != 1 || r.OK || !strings.Contains(r.Error, "KARYA_TEST_UNSET_KEY") {
		t.Fatalf("exit %d, %+v", code, r)
	}
}
