package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/pricing"
	"github.com/muthuishere/karya/core/transcript"
)

func TestUsageLedgerAppendAndFileLayout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	at := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	entry := UsageLedgerEntry{
		At:         at,
		Session:    "sess-1",
		Folder:     "/work/proj",
		Role:       roleMain,
		Model:      "claude-sonnet-5-5",
		Provider:   "anthropic",
		Input:      1000,
		Output:     200,
		CacheRead:  5000,
		CacheWrite: 300,
		OK:         true,
	}
	if err := appendUsageLedger(entry); err != nil {
		t.Fatalf("appendUsageLedger: %v", err)
	}

	p := filepath.Join(home, ".karya", "usage", "2026-12.jsonl")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("ledger file missing: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("ledger file perms = %o, want 0600", info.Mode().Perm())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var got UsageLedgerEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &got); err != nil {
		t.Fatalf("unmarshal ledger line: %v", err)
	}
	if got.Session != "sess-1" || got.Provider != "anthropic" || got.Model != "claude-sonnet-5-5" || got.Input != 1000 || got.Output != 200 || got.CacheRead != 5000 || got.CacheWrite != 300 || !got.OK {
		t.Fatalf("got entry = %+v", got)
	}
}

func TestUsageQueryPeriodsAndScopes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	folderA := t.TempDir()
	folderB := t.TempDir()

	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, now.Location())
	if today.After(now) {
		today = now.Add(-time.Minute)
	}
	threeDaysAgo := today.AddDate(0, 0, -3)
	sixtyDaysAgo := today.AddDate(0, 0, -60)

	entries := []UsageLedgerEntry{
		{At: today, Session: "s1", Folder: folderA, Role: roleMain, Provider: "anthropic", Model: "claude-sonnet-5-5", Input: 1_000_000, Output: 0, CacheRead: 0, CacheWrite: 0, OK: true},
		{At: today, Session: "s1", Folder: folderA, Role: roleChild, Provider: "anthropic", Model: "claude-sonnet-5-5", Input: 0, Output: 1_000_000, CacheRead: 0, CacheWrite: 0, OK: true},
		{At: today, Session: "s2", Folder: folderB, Role: roleMain, Provider: "ollama", Model: "llama3.2", Input: 500_000, Output: 100_000, OK: true},
		{At: threeDaysAgo, Session: "s3", Folder: folderA, Role: roleMain, Provider: "openai", Model: "gpt-4o", Input: 1_000_000, Output: 0, OK: true},
		{At: sixtyDaysAgo, Session: "s4", Folder: folderA, Role: roleSummary, Provider: "custom", Model: "mystery-99", Input: 100_000, Output: 50_000, OK: true},
	}
	for _, ent := range entries {
		if err := appendUsageLedger(ent); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	defer st.Close()
	eng, err := NewToolnexus(context.Background(), folderA, Provider{Model: "anthropic/claude-sonnet-5-5"}, loader.Load(loader.Paths{Root: folderA, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)

	runQ := func(arg string) UsageReport {
		t.Helper()
		out, err := queryUsage(s, context.Background(), "", arg)
		if err != nil {
			t.Fatalf("queryUsage(%q): %v", arg, err)
		}
		var rep UsageReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("queryUsage(%q) invalid json: %v\n%s", arg, err, out)
		}
		return rep
	}

	// Default: today + folder (folderA only: 2 calls, 1M in + 1M out on sonnet-5-5 = $3 + $15 = $18).
	r := runQ("")
	if r.Period != "today" || r.Scope != "folder" || r.Calls != 2 || r.CostStatus != pricing.StatusEstimated {
		t.Fatalf("default usage = %+v", r)
	}
	if r.CostUSD < 17.99 || r.CostUSD > 18.01 {
		t.Fatalf("default cost = %f, want 18.0", r.CostUSD)
	}
	if len(r.ByModel) != 1 || len(r.ByRole) != 2 {
		t.Fatalf("by_model=%+v by_role=%+v", r.ByModel, r.ByRole)
	}

	// today all: adds folderB's ollama/llama3.2 (na).
	r = runQ("today all")
	if r.Period != "today" || r.Scope != "all" || r.Calls != 3 || r.CostStatus != pricing.StatusEstimated {
		t.Fatalf("today all = %+v", r)
	}
	var sawOllama bool
	for _, m := range r.ByModel {
		if m.Model == "ollama/llama3.2" {
			sawOllama = true
			if m.CostStatus != pricing.StatusNA || m.CostUSD != 0 {
				t.Fatalf("ollama row = %+v", m)
			}
		}
	}
	if !sawOllama {
		t.Fatalf("ollama/llama3.2 missing in today all: %+v", r.ByModel)
	}

	// week folder: includes today + 3 days ago (adds gpt-4o 1M in = $2.50 -> $20.50).
	r = runQ("week folder")
	if r.Calls != 3 || r.CostUSD < 20.49 || r.CostUSD > 20.51 {
		t.Fatalf("week folder = %+v", r)
	}

	// month folder: includes current month entries in folderA, excludes 60-day-old entry and folderB.
	r = runQ("month folder")
	wantMonthCalls := 2
	if threeDaysAgo.Month() == now.Month() && threeDaysAgo.Year() == now.Year() {
		wantMonthCalls = 3
	}
	if r.Period != "month" || r.Scope != "folder" || r.Calls != wantMonthCalls {
		t.Fatalf("month folder = %+v, want calls=%d", r, wantMonthCalls)
	}

	// all all: includes 60-day-old custom/mystery-99 -> overall status "unknown".
	r = runQ("all all")
	if r.Calls != 5 || r.CostStatus != pricing.StatusUnknown {
		t.Fatalf("all all = %+v", r)
	}
	var sawUnknown bool
	for _, m := range r.ByModel {
		if m.Model == "custom/mystery-99" {
			sawUnknown = true
			if m.CostStatus != pricing.StatusUnknown || m.CostUSD != 0 {
				t.Fatalf("unknown row = %+v", m)
			}
		}
	}
	if !sawUnknown {
		t.Fatalf("custom/mystery-99 missing in all all: %+v", r.ByModel)
	}
}

func TestUsageQueryReloadsUserPrices(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()

	now := time.Now()
	if err := appendUsageLedger(UsageLedgerEntry{
		At:       now,
		Session:  "s1",
		Folder:   root,
		Role:     roleMain,
		Provider: "anthropic",
		Model:    "claude-sonnet-5-5",
		Input:    1_000_000,
		OK:       true,
	}); err != nil {
		t.Fatal(err)
	}

	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	defer st.Close()
	eng, err := NewToolnexus(context.Background(), root, Provider{Model: "anthropic/claude-sonnet-5-5"}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)

	// Before override: $3.00.
	out1, err := queryUsage(s, context.Background(), "", "today folder")
	if err != nil {
		t.Fatal(err)
	}
	var r1 UsageReport
	json.Unmarshal([]byte(out1), &r1)
	if r1.CostUSD < 2.99 || r1.CostUSD > 3.01 {
		t.Fatalf("initial cost = %f, want 3.0", r1.CostUSD)
	}

	// Write user prices.json override and reload.
	pricesPath := pricing.DefaultPath(home)
	os.MkdirAll(filepath.Dir(pricesPath), 0o700)
	if err := os.WriteFile(pricesPath, []byte(`{"updated":"2026-12-31","models":{"anthropic/claude-sonnet-5-5":{"input":9.0,"output":18.0}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reloadPrices()

	out2, err := queryUsage(s, context.Background(), "", "today folder")
	if err != nil {
		t.Fatal(err)
	}
	var r2 UsageReport
	json.Unmarshal([]byte(out2), &r2)
	if r2.PricesUpdated != "2026-12-31" || r2.CostUSD < 8.99 || r2.CostUSD > 9.01 {
		t.Fatalf("reloaded usage = %+v, want updated=2026-12-31 cost=9.0", r2)
	}
}

func TestModelCallAppendsToLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":400,\"cache_creation_input_tokens\":200}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50}}\n\n")
	}))
	defer srv.Close()

	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	defer st.Close()
	eng, err := NewToolnexus(context.Background(), root, Provider{
		BaseURL: srv.URL,
		Style:   tn.StyleAnthropic,
		Ref:     "anthropic/claude-sonnet-5-5",
		Model:   "claude-sonnet-5-5",
	}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	resp, err := eng.oneShot("s-ledger", roleMain, eng.provider).Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()

	ym := time.Now().Format("2006-01")
	p := filepath.Join(home, ".karya", "usage", ym+".jsonl")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ledger file not written: %v", err)
	}
	var got UsageLedgerEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &got); err != nil {
		t.Fatalf("unmarshal ledger: %v", err)
	}
	if got.Session != "s-ledger" || got.Folder != root || got.Provider != "anthropic" || got.Model != "claude-sonnet-5-5" || got.Input != 100 || got.Output != 50 || got.CacheRead != 400 || got.CacheWrite != 200 || !got.OK {
		t.Fatalf("ledger entry = %+v", got)
	}
}
