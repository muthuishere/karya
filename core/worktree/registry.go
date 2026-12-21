package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/portfile"
)

// The registry is <RuntimeDir>/worktrees.json: every worktree Karya made on
// this machine, with the sessions that ran in it.

// ErrGone is wrapped when a resumed session's worktree no longer exists.
// Its text starts with the stable code "worktree_gone".
var ErrGone = errors.New("worktree_gone")

// forget is how long a removed worktree's record is kept for resume checks.
const forget = 90 * 24 * time.Hour

var regMu sync.Mutex

type registry struct {
	Worktrees []*Worktree `json:"worktrees"`
}

func regPath() (string, error) {
	d, err := portfile.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "worktrees.json"), nil
}

func load() (*registry, string, error) {
	p, err := regPath()
	if err != nil {
		return nil, "", err
	}
	r := &registry{}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return r, p, nil
	}
	if err != nil {
		return nil, p, err
	}
	if err := json.Unmarshal(b, r); err != nil {
		return nil, p, fmt.Errorf("worktree registry %s: %w", p, err)
	}
	r.Worktrees = slices.DeleteFunc(r.Worktrees, func(w *Worktree) bool { return w == nil }) // a hand-edited null
	return r, p, nil
}

func (r *registry) save(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return osfile.Rename(tmp, p)
}

func (r *registry) find(path string) int {
	c := canon(path)
	for i, w := range r.Worktrees {
		if w.Path == path || canon(w.Path) == c {
			return i
		}
	}
	return -1
}

// update loads, applies f and saves.
func update(f func(r *registry) error) error {
	regMu.Lock()
	defer regMu.Unlock()
	r, p, err := load()
	if err != nil {
		return err
	}
	if err := f(r); err != nil {
		return err
	}
	return r.save(p)
}

// Register records w (replacing any record for the same path).
func Register(w *Worktree) error {
	return update(func(r *registry) error {
		if i := r.find(w.Path); i >= 0 {
			r.Worktrees[i] = w
		} else {
			r.Worktrees = append(r.Worktrees, w)
		}
		return nil
	})
}

// List returns every registered worktree, removed ones included.
func List() ([]*Worktree, error) {
	regMu.Lock()
	defer regMu.Unlock()
	r, _, err := load()
	if err != nil {
		return nil, err
	}
	return r.Worktrees, nil
}

// Lookup returns the live registration for dir (dir or one of its parents
// is a registered worktree that has not been removed).
func Lookup(dir string) (*Worktree, bool) {
	ws, err := List()
	if err != nil {
		return nil, false
	}
	c := canon(dir)
	for _, w := range ws {
		if w.Removed.IsZero() && within(c, canon(w.Path)) {
			return w, true
		}
	}
	return nil, false
}

// Bind records that session ran in the worktree at path and touches Used.
func Bind(path, session string) error {
	return update(func(r *registry) error {
		i := r.find(path)
		if i < 0 {
			return fmt.Errorf("worktree %s is not registered", path)
		}
		w := r.Worktrees[i]
		w.Used = time.Now().UTC()
		if session != "" && !slices.Contains(w.Sessions, session) {
			w.Sessions = append(w.Sessions, session)
		}
		return nil
	})
}

// ForSession returns the worktree session ran in, if any.
func ForSession(session string) (*Worktree, bool) {
	ws, err := List()
	if err != nil || session == "" {
		return nil, false
	}
	// A session bound to a removed worktree and later to a new one is in
	// the live one.
	var gone *Worktree
	for _, w := range ws {
		if slices.Contains(w.Sessions, session) {
			if w.Removed.IsZero() {
				return w, true
			}
			if gone == nil {
				gone = w
			}
		}
	}
	return gone, gone != nil
}

// CheckResume returns an ErrGone error when session was bound to a worktree
// that has since been removed, and the worktree when it still exists.
func CheckResume(session string) (*Worktree, error) {
	w, ok := ForSession(session)
	if !ok {
		return nil, nil
	}
	if fi, err := os.Stat(w.Path); !w.Removed.IsZero() || err != nil || !fi.IsDir() {
		return w, fmt.Errorf("%w: session %s ran in worktree %s, which no longer exists", ErrGone, session, w.Path)
	}
	return w, nil
}

// markRemoved drops the record for path, or keeps it marked removed when
// sessions were bound to it (so resuming them reports worktree_gone).
func markRemoved(path string) error {
	return update(func(r *registry) error {
		i := r.find(path)
		if i < 0 {
			return nil
		}
		if len(r.Worktrees[i].Sessions) == 0 {
			r.Worktrees = slices.Delete(r.Worktrees, i, i+1)
		} else {
			r.Worktrees[i].Removed = time.Now().UTC()
		}
		return nil
	})
}

// Reap removes registered git worktrees nobody has used for maxAge: clean,
// no commits since their base, not locked by git, and not inUse (a live
// session server). Records of directories that vanished are marked removed
// (and git's own registration pruned); removed records past 90 days are
// forgotten. It returns the paths it removed.
func Reap(ctx context.Context, maxAge time.Duration, inUse func(path string) bool) ([]string, error) {
	ws, err := List()
	if err != nil {
		return nil, err
	}
	var removed []string
	now := time.Now()
	for _, w := range ws {
		if !w.Removed.IsZero() {
			continue
		}
		fi, err := os.Stat(w.Path)
		if err != nil {
			if !w.Hook && w.Repo != "" {
				_, _ = git(ctx, w.Repo, "worktree", "prune")
			}
			_ = markRemoved(w.Path)
			continue
		}
		if w.Hook {
			continue // the hook owns it
		}
		last := w.Used
		if fi.ModTime().After(last) {
			last = fi.ModTime()
		}
		if now.Sub(last) < maxAge || (inUse != nil && inUse(w.Path)) || w.locked(ctx) {
			continue
		}
		if ch, err := w.Check(ctx); err != nil || ch.Lost() {
			continue
		}
		if err := w.Remove(ctx, false); err == nil {
			removed = append(removed, w.Path)
		}
	}
	err = update(func(r *registry) error {
		r.Worktrees = slices.DeleteFunc(r.Worktrees, func(w *Worktree) bool {
			return !w.Removed.IsZero() && now.Sub(w.Removed) > forget
		})
		return nil
	})
	return removed, err
}
