package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The consolidation ("dream") pass: a model proposes a reorganized store as
// a Plan; this file validates it and applies it. The model never touches the
// directory itself, so a bad reply changes nothing.

// DreamState is the store's bookkeeping for the idle trigger
// (.dream.json; not a memory file).
type DreamState struct {
	LastRun time.Time `json:"lastRun,omitzero"`
	LastTry time.Time `json:"lastTry,omitzero"` // last automatic attempt, successful or not
	Writes  int       `json:"writes"`           // memory writes since the last pass
}

func (st Store) stateFile() string { return filepath.Join(st.Dir, ".dream.json") }

// State is the store's dream bookkeeping (zero when none).
func (st Store) State() DreamState {
	var s DreamState
	if b, err := os.ReadFile(st.stateFile()); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func (st Store) setState(s DreamState) {
	if b, err := json.Marshal(s); err == nil {
		writeAtomic(st.stateFile(), b)
	}
}

// MarkTried records an automatic attempt, so a failing pass is not retried
// (and paid for) on every idle check.
func (st Store) MarkTried(now time.Time) {
	unlock := st.lock()
	defer unlock()
	s := st.State()
	s.LastTry = now.UTC()
	st.setState(s)
}

// bumpWrites counts a write (caller holds the lock and Dir exists).
func (st Store) bumpWrites() {
	s := st.State()
	s.Writes++
	st.setState(s)
}

// Plan is the reorganized store the model returns: the memories to keep (in
// index order) and the files to archive. A current file missing from both is
// archived too, so nothing is ever deleted.
type Plan struct {
	Memories []Entry  `json:"memories"`
	Archive  []string `json:"archive"`
	Notes    string   `json:"notes,omitempty"`
}

// ParsePlan reads a plan from a model reply, tolerating a code fence or
// prose around the JSON object.
func ParsePlan(reply string) (Plan, error) {
	s := strings.TrimSpace(reply)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return Plan{}, errors.New("dream: the reply has no JSON plan")
	}
	var p Plan
	if err := json.Unmarshal([]byte(s[i:j+1]), &p); err != nil {
		return Plan{}, fmt.Errorf("dream: bad plan: %w", err)
	}
	return p, nil
}

// DreamResult says what a pass changed.
type DreamResult struct {
	Kept, Written, Archived int
	ArchiveDir              string
}

// Snapshot is file -> version of the store as the model saw it.
func Snapshot(ens []Entry) map[string]string {
	m := make(map[string]string, len(ens))
	for _, en := range ens {
		m[en.File] = en.Version
	}
	return m
}

// ApplyPlan validates the whole plan first (names, sizes, secrets, the
// index cap) and only then writes: changed or dropped files go to
// archive/dream-<stamp>/, the plan's files are written, and MEMORY.md is
// rebuilt from their titles and hooks in plan order.
//
// snap is the store the model was shown (nil = the store as it is now). A
// file written or changed since then is left alone and keeps its pointer
// (after the plan's), so a memory saved while the model was thinking is
// never archived. A plan entry with an empty body keeps that file's body as
// it is on disk, so the model need not repeat what it does not change.
func (st Store) ApplyPlan(p Plan, snap map[string]string, secret SecretCheck, now time.Time) (DreamResult, error) {
	var res DreamResult
	if st.ReadOnly {
		return res, refuse("read_only", "the %s memory store is read-only", st.Name)
	}
	unlock := st.lock()
	defer unlock()
	cur, err := st.Entries()
	if err != nil {
		return res, err
	}
	old := map[string][]byte{}
	fresh := map[string]bool{}
	var freshNames []string
	for _, en := range cur {
		b, err := os.ReadFile(filepath.Join(st.Dir, en.File))
		if err != nil {
			return res, err
		}
		old[en.File] = b
		if v, ok := snap[en.File]; snap != nil && (!ok || v != version(b)) {
			fresh[en.File] = true
			freshNames = append(freshNames, en.File)
		}
	}
	seen := map[string]bool{}
	var mems []Entry
	for _, en := range p.Memories {
		if seen[en.File] {
			return res, refuse("refused", "dream plan names %s twice", en.File)
		}
		seen[en.File] = true
		if fresh[en.File] {
			continue // changed since the model read it: the newer write wins
		}
		if strings.TrimSpace(en.Body) == "" {
			b, ok := old[en.File]
			if !ok {
				return res, refuse("refused", "dream plan gives %s no body and there is no such file", en.File)
			}
			o := parseEntry(en.File, b)
			en.Body = o.Body
			if en.Title == "" {
				en.Title = o.Title
			}
			if en.Hook == "" {
				en.Hook = o.Hook
			}
			if en.Type == "" {
				en.Type = o.Type
			}
		}
		mems = append(mems, en)
	}
	if len(mems) == 0 && len(old) > len(fresh) {
		return res, refuse("refused", "dream plan keeps no memories; refusing to archive the whole store")
	}
	bodies := make([][]byte, len(mems))
	var lines []string
	for i, en := range mems {
		en.Updated = now
		b, err := st.validate(en, secret)
		if err != nil {
			return res, fmt.Errorf("dream plan: %w", err)
		}
		bodies[i] = b
		lines = append(lines, PointerLine(Entry{File: en.File, Title: strings.TrimSpace(en.Title), Hook: strings.TrimSpace(en.Hook)}))
	}
	for _, name := range freshNames {
		lines = append(lines, PointerLine(parseEntry(name, old[name])))
	}
	idx := joinLines(lines)
	if err := checkIndex(idx); err != nil {
		return res, fmt.Errorf("dream plan: %w", err)
	}
	for _, a := range p.Archive {
		if seen[a] {
			return res, refuse("refused", "dream plan both keeps and archives %s", a)
		}
	}
	planBy := map[string]Entry{}
	for _, en := range mems {
		planBy[en.File] = en
	}

	stamp := "dream-" + now.UTC().Format("20060102-150405")
	res.ArchiveDir = filepath.Join(st.Dir, archiveDir, stamp)
	for name, b := range old {
		if fresh[name] {
			continue
		}
		if !seen[name] {
			if err := st.archive(name, stamp); err != nil {
				return res, err
			}
			res.Archived++
			continue
		}
		if sameBody(b, planBy[name]) {
			continue
		}
		// Keep the previous version next to the dropped ones.
		if err := os.MkdirAll(res.ArchiveDir, 0o700); err != nil {
			return res, err
		}
		if err := writeAtomic(filepath.Join(res.ArchiveDir, name), b); err != nil {
			return res, err
		}
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return res, err
	}
	for i, en := range mems {
		if b, ok := old[en.File]; ok && sameBody(b, en) {
			res.Kept++
			continue
		}
		if err := writeAtomic(filepath.Join(st.Dir, en.File), bodies[i]); err != nil {
			return res, err
		}
		res.Written++
	}
	if err := writeAtomic(filepath.Join(st.Dir, IndexFile), idx); err != nil {
		return res, err
	}
	st.setState(DreamState{LastRun: now.UTC(), LastTry: st.State().LastTry})
	if res.Archived == 0 && res.Written == 0 {
		res.ArchiveDir = ""
	}
	return res, nil
}

// sameBody: the plan's entry for name has the same title, hook, type and
// body as the file on disk (the updated stamp aside).
func sameBody(old []byte, en Entry) bool {
	o := parseEntry(en.File, old)
	return strings.TrimSpace(o.Title) == strings.TrimSpace(en.Title) &&
		strings.TrimSpace(o.Hook) == strings.TrimSpace(en.Hook) &&
		o.Type == en.Type && strings.TrimSpace(o.Body) == strings.TrimSpace(en.Body)
}
