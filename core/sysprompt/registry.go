package sysprompt

import (
	"sort"
	"sync"
	"time"
)

// Context is what a session section builder knows when a session starts.
type Context struct {
	Root    string    // the folder the server serves
	Session string    // the session id
	Now     time.Time // when the session's prompt is composed
	Agent   bool      // the session runs an ACP or exec agent (it keeps its own memory and context)
}

// Builder makes one session section. Build runs once per session (when the
// session's prompt is first composed) and its result is pinned for the
// session's life, so it must not carry anything that changes turn to turn:
// send those through a reminder instead (Reminder, and the server's Remind).
type Builder struct {
	ID      string // also the Headings key when Heading is ""
	Heading string
	// Order places the section among the session sections, lower first.
	// Built-ins: environment 10, handover 20, crossmem 30, append 100.
	// Memory, output style and hook context fit in 40-90.
	Order int
	Build func(Context) string
}

var (
	regMu sync.Mutex
	reg   []Builder
)

// Register adds a session section for every session started after the
// call (typically from an init function). A later Register with the same
// ID replaces the earlier one.
func Register(b Builder) {
	regMu.Lock()
	defer regMu.Unlock()
	for i := range reg {
		if reg[i].ID == b.ID {
			reg[i] = b
			return
		}
	}
	reg = append(reg, b)
}

// Unregister removes the section with id (tests, feature switches).
func Unregister(id string) {
	regMu.Lock()
	defer regMu.Unlock()
	for i := range reg {
		if reg[i].ID == id {
			reg = append(reg[:i], reg[i+1:]...)
			return
		}
	}
}

// Registered is the registered builders in Order, then ID.
func Registered() []Builder {
	regMu.Lock()
	out := append([]Builder(nil), reg...)
	regMu.Unlock()
	SortBuilders(out)
	return out
}

// SortBuilders orders builders by Order, then ID, so composition is
// deterministic whatever the registration order.
func SortBuilders(bs []Builder) {
	sort.SliceStable(bs, func(i, j int) bool {
		if bs[i].Order != bs[j].Order {
			return bs[i].Order < bs[j].Order
		}
		return bs[i].ID < bs[j].ID
	})
}

// Build runs the builders for c and returns their sections, in order.
func Build(bs []Builder, c Context) []Section {
	var out []Section
	for _, b := range bs {
		if b.Build == nil {
			continue
		}
		out = append(out, Section{ID: b.ID, Heading: b.Heading, Scope: Session, Body: b.Build(c)})
	}
	return out
}

// Bare is the whole prompt in bare mode: the folder and the date, nothing
// else.
func Bare(root string, now time.Time) string {
	return "CWD: " + root + "\nDate: " + now.Format("2006-01-02")
}
