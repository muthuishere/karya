package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func ledgerRow(t *testing.T, folder, model string) string {
	t.Helper()
	b, err := json.Marshal(UsageLedgerEntry{At: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), Session: "s", Folder: folder, Role: roleMain, Model: model, Input: 10, Output: 2, OK: true})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCleanUsageLedgerRemovesOnlyTestRows(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	tmp := os.TempDir()
	dir := filepath.Join(home, ".karya", "usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := []string{
		ledgerRow(t, "/work/proj", "claude-sonnet-5-5"),
		ledgerRow(t, "/work/proj", "fake"),                                 // a real folder, whatever the model is called
		ledgerRow(t, filepath.Join(tmp, "scratch"), "claude-sonnet-5-5"),   // real work in a temporary folder
		ledgerRow(t, "/work/TestPlans2026/001", "claude-sonnet-5-5"),       // looks like a test folder, but not a temporary one
		ledgerRow(t, filepath.Join(tmp, "TestBench7", "notes"), "gpt-4o"),  // not the shape go test makes
		`{"at":"2026-12-05T09:00:00Z","folder":`,                           // a broken line is not ours to drop
		ledgerRow(t, "/work/proj/with \"quotes\" & <signs>", "some-model"), // kept byte for byte
	}
	fake := []string{
		ledgerRow(t, filepath.Join(tmp, "TestCacheTelemetryAnomalies123", "001"), "claude-test"),
		ledgerRow(t, filepath.Join(tmp, "TestE2E99", "002", "proj"), "fake"),
		ledgerRow(t, "/var/folders/ab/xyz/T/TestExcludeDynamicSectionsopenai42/001", "m"),
	}
	var all []string
	for i, k := range keep {
		all = append(all, k)
		if i < len(fake) {
			all = append(all, fake[i])
		}
	}
	dec := filepath.Join(dir, "2026-12.jsonl")
	nov := filepath.Join(dir, "2026-11.jsonl")
	before := strings.Join(all, "\n") + "\n"
	clean := keep[0] + "\n"
	for p, s := range map[string]string{dec: before, nov: clean} {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Looking changes nothing.
	got, err := CleanUsageLedger(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Path != dec || got[1].Rows != len(all) || got[1].Test != 3 || got[1].Models["claude-test"] != 1 || got[1].Backup != "" || got[0].Test != 0 {
		t.Fatalf("dry run = %+v", got)
	}
	if read(dec) != before {
		t.Fatal("a dry run changed the ledger")
	}

	got, err = CleanUsageLedger(true)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(keep, "\n") + "\n"; read(dec) != want {
		t.Fatalf("cleaned file:\n%s\nwant:\n%s", read(dec), want)
	}
	if got[1].Backup == "" || read(got[1].Backup) != before {
		t.Fatalf("backup %q does not hold the original file", got[1].Backup)
	}
	if got[0].Backup != "" || read(nov) != clean {
		t.Fatal("a month without test rows was touched")
	}
	// The backup is not read as usage.
	rows, err := readUsageLedger(time.Time{}, "")
	if err != nil || len(rows) != len(keep)-1+1 { // the broken line is skipped, November adds one
		t.Fatalf("ledger reads %d rows, %v", len(rows), err)
	}
	if again, err := CleanUsageLedger(true); err != nil || again[1].Test != 0 || again[1].Backup != "" {
		t.Fatalf("second run = %+v, %v", again, err)
	}
}

// Servers of other folders keep appending while the ledger is cleaned, and
// take no lock: none of their rows may be lost or doubled.
func TestCleanUsageLedgerWhileServersAppend(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".karya", "usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "2026-12.jsonl")
	fake := ledgerRow(t, filepath.Join(os.TempDir(), "TestX1", "001"), "claude-test")
	if err := os.WriteFile(p, []byte(strings.Repeat(fake+"\n", 2000)), 0o600); err != nil {
		t.Fatal(err)
	}
	const writers, each = 4, 200
	rows := make([][]string, writers)
	for w := range rows {
		for i := 0; i < each; i++ {
			rows[w] = append(rows[w], ledgerRow(t, "/work/proj", fmt.Sprintf("m-%d-%d", w, i)))
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := range rows {
		wg.Add(1)
		go func() { // another process: open, one write, close, without ledgerMu
			defer wg.Done()
			for _, r := range rows[w] {
				f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					errs <- err
					continue
				}
				if _, err := f.WriteString(r + "\n"); err != nil {
					errs <- err
				}
				f.Close()
			}
		}()
	}
	if _, err := CleanUsageLedger(true); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, l := range ledgerLines(b) {
		seen[string(l)]++
	}
	if seen[fake] != 0 {
		t.Fatalf("%d test rows left", seen[fake])
	}
	for _, rs := range rows {
		for _, r := range rs {
			if seen[r] != 1 {
				t.Fatalf("row written %d times, want 1: %s", seen[r], r)
			}
		}
	}
}
