//go:build !windows

package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestFallbackSwitchesProvider: the first provider is out of credit (402), the
// second answers. The turn finishes on the second, the status line and
// ctl status say so, and the session stays on it.
func TestFallbackSwitchesProvider(t *testing.T) {
	var broke atomic.Int32
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		broke.Add(1)
		http.Error(w, `{"error":"out of credit, could afford 2473 tokens"}`, 402)
	}))
	t.Cleanup(empty.Close)
	good := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "fallback answer"} })

	cfg, _ := json.Marshal(map[string]any{
		"model": "broke/m1",
		"provider": map[string]any{
			"broke": map[string]any{"baseURL": empty.URL + "/v1", "key": "env:FAKE_KEY"},
			"good":  good.providerJSON(),
		},
		"fallback": map[string]any{"enabled": true, "models": []string{"good/m2"}},
	})
	r := startTUI(t, string(cfg), "broke/m1", "fbrun")
	r.must("send", "hello")
	r.must("wait", "idle", "--timeout", "30s")
	s := r.state()
	if s.LastAssistant != "fallback answer" {
		t.Fatalf("reply %q\nscreen:\n%s", s.LastAssistant, s.Screen)
	}
	if !strings.Contains(s.Screen, "broke/m1 failed (credit): switching to good/m2") || !strings.Contains(s.Screen, "↪ good/m2") {
		t.Fatalf("no notice or status marker:\n%s", s.Screen)
	}
	var st struct {
		Model        string `json:"model"`
		FellBackFrom string `json:"fell_back_from"`
	}
	if err := json.Unmarshal([]byte(r.must("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	if st.Model != "good/m2" || st.FellBackFrom != "broke/m1" {
		t.Fatalf("status = %+v", st)
	}
	r.must("send", "again")
	r.must("wait", "idle", "--timeout", "30s")
	if broke.Load() != 1 {
		t.Fatalf("the failed provider was asked %d times, want 1", broke.Load())
	}
}
