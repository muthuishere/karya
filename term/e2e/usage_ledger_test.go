//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPrintUsageMatchesLedger: karya -p --output-format json reports the
// turn's usage as the provider billed it, the same numbers the usage ledger
// records. Anthropic's message_delta repeats the cumulative input and cache
// fields; they used to be added to message_start's, doubling input and cache.
func TestPrintUsageMatchesLedger(t *testing.T) {
	api := newFakeAPI(t, "anthropic", echoThenDone(toolCall{"bash", map[string]any{"command": "echo hi"}}))
	api.promptTokens, api.cumulative = 40, true
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	so, se, code := e.karya(folder(t), "fake/m1", "json", nil, "run echo")
	var out struct {
		Status string `json:"status"`
		Usage  struct {
			Input      int `json:"input_tokens"`
			Output     int `json:"output_tokens"`
			CacheRead  int `json:"cache_read"`
			CacheWrite int `json:"cache_write"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(so), &out); err != nil || code != 0 {
		t.Fatalf("exit %d %v\nstdout %s\nstderr %s", code, err, so, se)
	}
	b, err := os.ReadFile(filepath.Join(e.home, ".karya", "usage", time.Now().Format("2006-01")+".jsonl"))
	if err != nil {
		t.Fatalf("no usage ledger: %v", err)
	}
	var in, outTok, read, write, rows int
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r struct {
			Role       string `json:"role"`
			Input      int    `json:"input"`
			Output     int    `json:"output"`
			CacheRead  int    `json:"cache_read"`
			CacheWrite int    `json:"cache_write"`
		}
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		rows++
		in, outTok, read, write = in+r.Input, outTok+r.Output, read+r.CacheRead, write+r.CacheWrite
	}
	calls := len(api.all())
	if rows != calls || calls < 2 {
		t.Fatalf("%d ledger rows for %d model calls (want one per call, at least 2):\n%s", rows, calls, b)
	}
	u := out.Usage
	if u.Input != in || u.CacheRead != read || u.CacheWrite != write || u.Output != outTok {
		t.Fatalf("-p usage in %d read %d write %d out %d, ledger in %d read %d write %d out %d", u.Input, u.CacheRead, u.CacheWrite, u.Output, in, read, write, outTok)
	}
	if in != 40*calls || read != 1000*calls {
		t.Fatalf("ledger in %d read %d over %d calls, want %d and %d", in, read, calls, 40*calls, 1000*calls)
	}
}
