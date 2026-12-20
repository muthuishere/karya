// Package herdr reports the terminal's state to Herdr when it runs inside a
// Herdr pane (HERDR_ENV=1 and HERDR_PANE_ID set): working / blocked / idle,
// the session id and a resume command, and releases the pane on exit.
// Outside Herdr, or if the herdr binary is missing, every call is a no-op.
package herdr

import (
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// States herdr accepts.
const (
	Idle    = "idle"
	Working = "working"
	Blocked = "blocked"
)

const source = "karya"

// Reporter sends lifecycle reports in order, off the UI thread, and drops
// a report it cannot deliver (herdr down) instead of blocking.
type Reporter struct {
	bin, pane, agent string
	resume           []string // command that resumes a session, without the id
	run              func(name string, args ...string) error

	mu      sync.Mutex
	seq     int
	last    string // last state+session sent, to skip repeats
	session string
	q       chan []string
	done    chan struct{}
}

// New returns a reporter for this pane, or nil outside Herdr. agent is the
// label herdr shows; resume is e.g. ["karya-term", "--resume"].
func New(agent string, resume []string) *Reporter {
	if os.Getenv("HERDR_ENV") != "1" || os.Getenv("HERDR_PANE_ID") == "" {
		return nil
	}
	bin := os.Getenv("HERDR_BIN_PATH")
	if bin == "" {
		p, err := exec.LookPath("herdr")
		if err != nil {
			return nil
		}
		bin = p
	}
	return newReporter(bin, os.Getenv("HERDR_PANE_ID"), agent, resume, func(name string, args ...string) error {
		c := exec.Command(name, args...)
		t := time.AfterFunc(3*time.Second, func() { c.Process.Kill() })
		defer t.Stop()
		return c.Run()
	})
}

func newReporter(bin, pane, agent string, resume []string, run func(string, ...string) error) *Reporter {
	r := &Reporter{bin: bin, pane: pane, agent: agent, resume: resume, run: run, q: make(chan []string, 32), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for args := range r.q {
			r.run(r.bin, args...) // best effort: herdr falls back to process detection
		}
	}()
	return r
}

// State reports state for session (session may be "" before the first turn).
// message is shown by herdr (e.g. the pending question when blocked).
func (r *Reporter) State(state, session, message string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := state + "\x00" + session + "\x00" + message
	if key == r.last {
		return
	}
	r.last = key
	r.seq++
	args := []string{"pane", "report-agent", "--source", source, "--agent", r.agent, "--state", state, "--seq", strconv.Itoa(r.seq)}
	if message != "" {
		args = append(args, "--message", message)
	}
	if session != "" {
		args = append(args, "--agent-session-id", session, r.pane)
		if session != r.session && len(r.resume) > 0 {
			args = append(append(append(args, "--"), r.resume...), session)
		}
		r.session = session
	} else {
		args = append(args, r.pane)
	}
	select {
	case r.q <- args:
	default: // herdr is not keeping up; the next report carries the current state
	}
}

// Release hands the pane back to herdr's process detection and waits
// (briefly) for pending reports. Call on exit.
func (r *Reporter) Release() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.seq++
	args := []string{"pane", "release-agent", "--source", source, "--agent", r.agent, "--seq", strconv.Itoa(r.seq), r.pane}
	r.mu.Unlock()
	r.q <- args
	close(r.q)
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
	}
}
