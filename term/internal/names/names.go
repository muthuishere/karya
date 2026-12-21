// Package names keeps session names unique among the live sessions on this
// machine. A name is a claim file under <RuntimeDir>/names/, created with
// O_EXCL; it is held while the terminal process that wrote it is alive. A
// second live session asking for a held name gets the next free "name-2",
// "name-3", ... instead (it yields). A claim whose process is gone is taken
// over (superseded).
//
// Stdlib (plus core/portfile for the runtime dir) only: the terminal links it.
package names

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/portfile"
)

// Outcome says how a name was acquired.
type Outcome string

const (
	// Acquired: the name was free (or already ours).
	Acquired Outcome = "acquired"
	// Yielded: the asked-for name is held by another live session; a
	// numbered variant was taken instead.
	Yielded Outcome = "yielded"
	// Superseded: the asked-for name was claimed by a session that is no
	// longer running; the claim was taken over.
	Superseded Outcome = "superseded"
)

// Claim is one claim file.
type Claim struct {
	Name    string    `json:"name"`
	PID     int       `json:"pid"`
	Session string    `json:"session,omitempty"`
	Dir     string    `json:"dir,omitempty"`
	At      time.Time `json:"at"`
}

// Result is what Acquire did: Name is the name now held, Asked the one asked for.
type Result struct {
	Name    string  `json:"name"`
	Asked   string  `json:"asked"`
	Outcome Outcome `json:"outcome"`
}

// Message is the user-facing line for a result.
func (r Result) Message() string {
	if r.Outcome == Yielded {
		return fmt.Sprintf("Session renamed to: %s (%q is held by another live session on this machine)", r.Name, r.Asked)
	}
	return "Session renamed to: " + r.Name
}

// maxTries bounds the numbered variants tried after a held name.
const maxTries = 50

// alive reports whether a process is running; tests replace it.
var alive = processAlive

// Dir is where claims live.
func Dir() (string, error) {
	rt, err := portfile.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(rt, "names"), nil
}

// Normalize trims a name and collapses its inner whitespace.
func Normalize(name string) string { return strings.Join(strings.Fields(name), " ") }

func key(name string) string {
	h := sha256.Sum256([]byte(strings.ToLower(Normalize(name))))
	return hex.EncodeToString(h[:8])
}

func path(dir, name string) string { return filepath.Join(dir, key(name)+".json") }

// Acquire claims name for (pid, session). A claim already held by the same
// pid or the same session is simply refreshed.
func Acquire(name string, pid int, session, folder string) (Result, error) {
	name = Normalize(name)
	if name == "" {
		return Result{}, errors.New("empty name")
	}
	dir, err := Dir()
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Result{}, err
	}
	res := Result{Asked: name, Outcome: Acquired}
	for i := 1; i <= maxTries; i++ {
		cand := name
		if i > 1 {
			cand = fmt.Sprintf("%s-%d", name, i)
		}
		got, superseded, err := tryClaim(dir, Claim{Name: cand, PID: pid, Session: session, Dir: folder, At: time.Now()})
		if err != nil {
			return Result{}, err
		}
		if !got {
			res.Outcome = Yielded
			continue
		}
		res.Name = cand
		if superseded && res.Outcome != Yielded {
			res.Outcome = Superseded
		}
		return res, nil
	}
	return Result{}, fmt.Errorf("no free variant of %q (tried %d)", name, maxTries)
}

// tryClaim takes one exact name. got=false means a live other session holds it.
func tryClaim(dir string, c Claim) (got, superseded bool, err error) {
	p := path(dir, c.Name)
	for attempt := 0; attempt < 3; attempt++ {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			werr := json.NewEncoder(f).Encode(c)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				os.Remove(p)
				return false, false, errors.Join(werr, cerr)
			}
			return true, superseded, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return false, false, err
		}
		old, rerr := read(p)
		switch {
		case rerr == nil && (old.PID == c.PID || (c.Session != "" && old.Session == c.Session)):
			// Ours already, or the same session open in another terminal:
			// a name belongs to the session, so refresh it.
			return true, false, rewrite(p, c)
		case rerr == nil && alive(old.PID):
			return false, false, nil
		case rerr != nil && fresh(p):
			// Created this instant and not yet written: another terminal is
			// claiming it right now (taking it over would give both the name).
			return false, false, nil
		}
		// Dead holder or unreadable claim: take it over.
		superseded = true
		os.Remove(p)
	}
	return false, false, fmt.Errorf("claim %q: lost the race repeatedly", c.Name)
}

// fresh: the claim file was written in the last two seconds.
func fresh(p string) bool {
	st, err := os.Stat(p)
	return err == nil && time.Since(st.ModTime()) < 2*time.Second
}

func read(p string) (Claim, error) {
	var c Claim
	b, err := os.ReadFile(p)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func rewrite(p string, c Claim) error {
	b, _ := json.Marshal(c)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return osfile.Rename(tmp, p)
}

// Release drops name if pid holds it.
func Release(name string, pid int) {
	if Normalize(name) == "" {
		return
	}
	dir, err := Dir()
	if err != nil {
		return
	}
	p := path(dir, name)
	if c, err := read(p); err == nil && c.PID == pid {
		os.Remove(p)
	}
}

// Live lists the claims whose process is still running.
func Live() ([]Claim, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Claim
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if c, err := read(filepath.Join(dir, e.Name())); err == nil && alive(c.PID) {
			out = append(out, c)
		}
	}
	return out, nil
}
