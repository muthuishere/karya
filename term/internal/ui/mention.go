package ui

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const (
	maxMentionFiles = 5000 // files listed per menu open
	maxMentionHits  = 50   // matches kept; the dropdown shows maxSuggest at a time
)

// mention is the @-file completion: the files of the session folder, listed
// once each time the menu opens, and the matches for the token being typed.
type mention struct {
	loaded  bool
	loading bool // the listing runs off the UI loop
	slow    bool // it has run for mentionSlow: say so
	id      int  // which listing (Model.atSeq)
	files   []string
	query   string
	hits    []string
	off     bool // esc closed the menu for this token
}

// mentionSlow is how long a listing runs before the menu shows it is busy.
const mentionSlow = 150 * time.Millisecond

type mentionFilesMsg struct {
	id    int
	files []string
}

type mentionSlowMsg struct{ id int }

// listFolder is listFiles; tests replace it.
var listFolder = listFiles

// listMentions starts listing the folder when a mention has just begun. It
// runs beside the UI: git can take seconds in a big or cold repository.
func (m *Model) listMentions() tea.Cmd {
	m.mentionHits() // forgets the last word's list once that word is done
	if _, ok := mentionToken(m.comp.Value()); !ok || m.ask != nil || m.pick != nil || m.at.off || m.at.loaded || m.at.loading {
		return nil
	}
	m.atSeq++
	id, dir, list := m.atSeq, m.cfg.Dir, listFolder
	m.at.loading, m.at.id = true, id
	return tea.Batch(
		func() tea.Msg { return mentionFilesMsg{id, list(dir)} },
		tea.Tick(mentionSlow, func(time.Time) tea.Msg { return mentionSlowMsg{id} }),
	)
}

// gotMentionFiles opens the menu on a finished listing, unless the word it
// was for is gone.
func (m *Model) gotMentionFiles(msg mentionFilesMsg) {
	q, ok := mentionToken(m.comp.Value())
	if !ok || !m.at.loading || msg.id != m.at.id {
		return
	}
	m.at.loading, m.at.loaded, m.at.files = false, true, msg.files
	m.at.query, m.at.hits = q, matchFiles(msg.files, q)
	m.sugAt = 0
}

// MentionLoading reports whether an open @file menu still waits for its list.
func (m *Model) MentionLoading() bool { m.mentionHits(); return m.at.loading && !m.at.off }

// mentionToken is the "@partial" word at the end of the composer (without
// the @), and whether there is one. The @ must start a word.
func mentionToken(v string) (string, bool) {
	i := strings.LastIndexAny(v, " \t\n")
	w := v[i+1:]
	if !strings.HasPrefix(w, "@") {
		return "", false
	}
	return w[1:], true
}

// mentionHits lists the files matching the token being typed, best first.
// Empty when no token is being typed, a prompt or picker is open, esc closed
// the menu, or the listing is still running.
func (m *Model) mentionHits() []string {
	q, ok := mentionToken(m.comp.Value())
	if !ok || m.ask != nil || m.pick != nil {
		m.at = mention{} // the next @ lists the folder again
		return nil
	}
	if m.at.off || !m.at.loaded {
		return nil
	}
	if q != m.at.query {
		m.at.query, m.at.hits = q, matchFiles(m.at.files, q)
		m.sugAt = 0
	}
	return m.at.hits
}

// completeMention replaces the token with the highlighted file ("@path ").
func (m *Model) completeMention() bool {
	hits := m.mentionHits()
	if len(hits) == 0 {
		return false
	}
	v := m.comp.Value()
	m.comp.SetValue(v[:len(v)-len(m.at.query)] + hits[min(m.sugAt, len(hits)-1)] + " ")
	m.comp.CursorEnd()
	m.sugAt = 0
	return true
}

// isKaryaInternal reports whether a slash-separated relative path is inside
// Karya's own .karya/ directory.
func isKaryaInternal(p string) bool {
	return p == ".karya" || strings.HasPrefix(p, ".karya/") || strings.Contains(p, "/.karya/")
}

// listFiles is the folder's files as slash-separated relative paths: what
// git tracks or would track when the folder is in a repository, otherwise a
// walk that skips .git, .karya, node_modules and dot-directories. Capped.
func listFiles(dir string) []string {
	if dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output(); err == nil && len(out) > 0 {
		raw := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
		files := make([]string, 0, min(len(raw), maxMentionFiles))
		for _, f := range raw {
			if f == "" || isKaryaInternal(f) {
				continue
			}
			files = append(files, f)
			if len(files) >= maxMentionFiles {
				break
			}
		}
		return files
	}
	var files []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: skip it
		}
		name := d.Name()
		if d.IsDir() {
			if p != dir && (name == ".karya" || name == "node_modules" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		if len(files) >= maxMentionFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return files
}

// matchFiles ranks files against q, case-insensitively: a file name that
// starts with q, then one that contains it, then a path that contains it,
// then a path with q's letters in order. Ties: shorter path, then by name.
func matchFiles(files []string, q string) []string {
	q = strings.ToLower(q)
	type hit struct {
		path string
		rank int
	}
	var hits []hit
	for _, f := range files {
		if r := mentionRank(strings.ToLower(f), q); r >= 0 {
			hits = append(hits, hit{f, r})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if len(a.path) != len(b.path) {
			return len(a.path) < len(b.path)
		}
		return a.path < b.path
	})
	if len(hits) > maxMentionHits {
		hits = hits[:maxMentionHits]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.path
	}
	return out
}

// mentionRank is how well a lower-cased path matches q (lower is better), or
// -1 when it does not.
func mentionRank(path, q string) int {
	base := path[strings.LastIndex(path, "/")+1:]
	switch {
	case q == "" || strings.HasPrefix(base, q):
		return 0
	case strings.Contains(base, q):
		return 1
	case strings.Contains(path, q):
		return 2
	}
	i := 0
	for j := 0; j < len(path) && i < len(q); j++ {
		if path[j] == q[i] {
			i++
		}
	}
	if i == len(q) {
		return 3
	}
	return -1
}
