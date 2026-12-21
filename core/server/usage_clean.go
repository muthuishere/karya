package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/osfile"
)

// Until v0.1.8 Karya's own tests wrote their fake model calls into the
// developer's usage ledger. CleanUsageLedger takes those rows out.

// goTestDir matches the folder go test makes for a test (t.TempDir): a
// "TestName<digits>" folder with a numbered one in it. A real session run
// somewhere under /tmp does not look like that and is kept.
var goTestDir = regexp.MustCompile(`(^|[/\\])Test[^/\\]*[0-9]+[/\\][0-9]{3}([/\\]|$)`)

// testRow reports whether a ledger line came from a go test run.
func testRow(line []byte) (UsageLedgerEntry, bool) {
	var ent UsageLedgerEntry
	if json.Unmarshal(line, &ent) != nil {
		return ent, false // not ours to judge: kept
	}
	return ent, inTempDir(ent.Folder) && goTestDir.MatchString(ent.Folder)
}

// inTempDir reports whether dir is under a system temporary folder.
func inTempDir(dir string) bool {
	roots := []string{os.TempDir(), "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"}
	if r, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
		roots = append(roots, r)
	}
	for _, r := range roots {
		if r = filepath.Clean(r); r != string(filepath.Separator) && strings.HasPrefix(dir, r+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// UsageCleanFile is what CleanUsageLedger found in one month's file.
type UsageCleanFile struct {
	Path   string         `json:"path"`
	Rows   int            `json:"rows"`
	Test   int            `json:"test_rows"`
	Models map[string]int `json:"models"`           // the test rows by model
	Backup string         `json:"backup,omitempty"` // the file as it was, once cleaned
}

// ledgerSettle is how long a cleaned file's old self is watched for a row a
// running server was still writing. A row is one write right after an open.
var ledgerSettle = 300 * time.Millisecond

// CleanUsageLedger finds the rows written by test runs in ~/.karya/usage and,
// with apply, removes them. Nothing is ever deleted: each changed month's file
// is moved to usage/backup first.
//
// Running servers append to the same files and take no lock, so the file is
// not rewritten in place. It is moved away, which makes the servers start a
// new one, and the rows to keep are appended to that; whatever a server was
// still writing to the old file is then carried over too.
func CleanUsageLedger(apply bool) ([]UsageCleanFile, error) {
	dir, err := usageLedgerDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []UsageCleanFile
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		f := UsageCleanFile{Path: filepath.Join(dir, de.Name()), Models: map[string]int{}}
		b, err := osfile.ReadFile(f.Path)
		if err != nil {
			return out, err
		}
		for _, line := range ledgerLines(b) {
			f.Rows++
			if ent, test := testRow(line); test {
				f.Test++
				f.Models[ent.Model]++
			}
		}
		if apply && f.Test > 0 {
			if err := cleanLedgerFile(&f); err != nil {
				return append(out, f), err
			}
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func cleanLedgerFile(f *UsageCleanFile) error {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	bdir := filepath.Join(filepath.Dir(f.Path), "backup")
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		return err
	}
	backup := filepath.Join(bdir, filepath.Base(f.Path)+"."+time.Now().UTC().Format("20060102T150405.000000000"))
	if err := osfile.Rename(f.Path, backup); err != nil {
		return err
	}
	f.Backup = backup
	done := 0 // bytes of the backup already carried over
	carry := func() error {
		b, err := osfile.ReadFile(backup)
		if err != nil {
			return err
		}
		var keep []byte
		for _, line := range ledgerLines(b[done:]) {
			if _, test := testRow(line); !test {
				keep = append(append(keep, line...), '\n')
			}
		}
		done = len(b)
		if len(keep) == 0 {
			return nil
		}
		w, err := os.OpenFile(f.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := w.Write(keep); err != nil {
			w.Close()
			return err
		}
		return w.Close()
	}
	err := carry()
	if err == nil {
		time.Sleep(ledgerSettle)
		err = carry()
	}
	if err != nil {
		return fmt.Errorf("%s: %w; the file as it was is %s", f.Path, err, backup)
	}
	return nil
}

func ledgerLines(b []byte) [][]byte {
	var out [][]byte
	for _, l := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(l)) > 0 {
			out = append(out, l)
		}
	}
	return out
}
