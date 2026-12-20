package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// File history: Karya's own record of what the file tools changed, so /rewind
// can put files back without Git. Before edit, write, apply_patch or
// notebook_edit runs, the file's content (or "it did not exist") is saved
// under <root>/.karya/file-history/<session>/, next to the session store.
// Changes made by bash, and by tools running in another session (a thread's
// worker), are not recorded.

// maxSnapshotBytes bounds one saved file. A larger file is recorded as
// skipped: rewind names it and leaves it alone.
const maxSnapshotBytes = 2 << 20

// fhEntry is one line of a session's index.jsonl. A line with Turn set opens
// a turn (Start = messages in the history before it); the lines after it are
// the files that turn touched, in order.
type fhEntry struct {
	Turn    bool   `json:"turn,omitempty"`
	Start   int    `json:"start,omitempty"`
	Path    string `json:"path,omitempty"`
	Existed bool   `json:"existed,omitempty"`
	Blob    string `json:"blob,omitempty"` // file under the session folder holding the prior content
	Mode    uint32 `json:"mode,omitempty"`
	Skipped bool   `json:"skipped,omitempty"` // larger than maxSnapshotBytes, or not a regular file
}

type fileHistory struct {
	mu      sync.Mutex
	dir     string         // <root>/.karya/file-history
	pending map[string]int // session -> history length at the start of a turn that has saved nothing yet
}

func newFileHistory(root string) *fileHistory {
	return &fileHistory{dir: filepath.Join(root, ".karya", "file-history"), pending: map[string]int{}}
}

var fhUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func (f *fileHistory) sessionDir(session string) string {
	return filepath.Join(f.dir, fhUnsafe.ReplaceAllString(session, "_"))
}

// beginTurn notes that a turn starts with start messages in the history. The
// turn is written to disk only when it first changes a file.
func (f *fileHistory) beginTurn(session string, start int) {
	f.mu.Lock()
	f.pending[session] = start
	f.mu.Unlock()
}

func (f *fileHistory) read(session string) []fhEntry {
	fh, err := os.Open(filepath.Join(f.sessionDir(session), "index.jsonl"))
	if err != nil {
		return nil
	}
	defer fh.Close()
	var out []fhEntry
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e fhEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func (f *fileHistory) write(session string, entries []fhEntry) error {
	var b strings.Builder
	for _, e := range entries {
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	return os.WriteFile(filepath.Join(f.sessionDir(session), "index.jsonl"), []byte(b.String()), 0o600)
}

// snapshot saves each path's current state, once per turn, before a tool
// changes it. Best effort: a failure here must not stop the tool.
func (f *fileHistory) snapshot(session string, paths []string) error {
	if f == nil || len(paths) == 0 {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	dir := f.sessionDir(session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries := f.read(session)
	n := len(entries)
	if start, ok := f.pending[session]; ok {
		entries = append(entries, fhEntry{Turn: true, Start: start})
		delete(f.pending, session)
	}
	seen := map[string]bool{} // already saved in this turn
	for i := len(entries) - 1; i >= 0 && !entries[i].Turn; i-- {
		seen[entries[i].Path] = true
	}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		e := fhEntry{Path: p}
		st, err := os.Lstat(p)
		switch {
		case err != nil: // did not exist: rewind removes it
		case !st.Mode().IsRegular() || st.Size() > maxSnapshotBytes:
			e.Existed, e.Skipped = true, true
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("file history: %w", err)
			}
			e.Existed, e.Mode = true, uint32(st.Mode().Perm())
			e.Blob = fmt.Sprintf("%06d.bin", len(entries))
			if err := os.WriteFile(filepath.Join(dir, e.Blob), data, 0o600); err != nil {
				return fmt.Errorf("file history: %w", err)
			}
		}
		entries = append(entries, e)
	}
	if len(entries) == n {
		return nil
	}
	return f.write(session, entries)
}

// restore puts back every file changed by the turns that started at or after
// message cut, to its state before the earliest of them, and forgets those
// turns. It returns the files restored and the ones it could not restore.
// Turns from before a compaction (their start no longer fits the history)
// are left alone.
func (f *fileHistory) restore(session string, cut int) (restored, skipped []string, err error) {
	if f == nil {
		return nil, nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.pending, session)
	entries := f.read(session)
	from, prev := -1, -1
	for i := len(entries) - 1; i >= 0; i-- {
		if !entries[i].Turn {
			continue
		}
		if entries[i].Start < cut || (prev >= 0 && entries[i].Start > prev) {
			break
		}
		from, prev = i, entries[i].Start
	}
	if from < 0 {
		return nil, nil, nil
	}
	dir := f.sessionDir(session)
	done := map[string]bool{}
	for _, e := range entries[from:] {
		if e.Turn || done[e.Path] { // the first save of a path is its state before these turns
			continue
		}
		done[e.Path] = true
		switch {
		case e.Skipped:
			skipped = append(skipped, e.Path)
		case !e.Existed:
			if rerr := os.Remove(e.Path); rerr != nil && !os.IsNotExist(rerr) {
				err = rerr
				skipped = append(skipped, e.Path)
				continue
			}
			restored = append(restored, e.Path)
		default:
			data, rerr := os.ReadFile(filepath.Join(dir, e.Blob))
			if rerr == nil {
				if rerr = os.MkdirAll(filepath.Dir(e.Path), 0o755); rerr == nil {
					rerr = os.WriteFile(e.Path, data, os.FileMode(e.Mode))
				}
			}
			if rerr != nil {
				err = rerr
				skipped = append(skipped, e.Path)
				continue
			}
			restored = append(restored, e.Path)
		}
	}
	for _, e := range entries[from:] {
		if e.Blob != "" {
			os.Remove(filepath.Join(dir, e.Blob))
		}
	}
	if werr := f.write(session, entries[:from]); werr != nil && err == nil {
		err = werr
	}
	return restored, skipped, err
}

var patchFileRe = regexp.MustCompile(`(?m)^\*\*\* (?:Add|Update|Delete) File: (.+)$`)

// changedPaths is the files a file-changing tool call is about to touch, as
// absolute paths; nil for any other tool.
func changedPaths(root, name string, args map[string]any) []string {
	name, args = unwrapCall(name, args)
	var rel []string
	switch name {
	case "edit", "write", "notebook_edit":
		for _, k := range []string{"path", "file_path", "filePath"} {
			if p, _ := args[k].(string); p != "" {
				rel = append(rel, p)
				break
			}
		}
	case "apply_patch":
		text, _ := args["patchText"].(string)
		for _, m := range patchFileRe.FindAllStringSubmatch(text, -1) {
			rel = append(rel, strings.TrimSpace(m[1]))
		}
	}
	out := make([]string, 0, len(rel))
	for _, p := range rel {
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

// snapshotBeforeTool saves what a file tool is about to change (engine.go).
func (e *Toolnexus) snapshotBeforeTool(session, name string, args map[string]any) {
	if err := e.fhist.snapshot(session, changedPaths(e.root, name, args)); err != nil {
		logf("file history: session %s: %v (rewind will not restore this change)", session, err)
	}
}

// showPaths lists paths for a person: relative to root when inside it.
func showPaths(root string, paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
			p = r
		}
		out[i] = filepath.ToSlash(p)
	}
	return strings.Join(out, ", ")
}
