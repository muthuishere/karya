package server

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// RewindResult is what /rewind reports.
type RewindResult struct {
	Prompt    string   // the oldest dropped prompt, so the user can edit and resend it
	Removed   int      // messages dropped from the active history
	Remaining int      // messages left
	Restored  []string // files put back to their state before the dropped prompts
	Skipped   []string // files changed by the dropped prompts that could not be put back
}

// Rewind drops the last n user prompts and everything after them from the
// session's active history. It is the way back from a poisoned history (a
// bad compaction summary, a corrupted reply) without waiting for a new build.
// The store keeps its append-only log, so nothing is lost on disk. Files that
// edit, write, apply_patch and notebook_edit changed in the dropped turns go
// back to their state before them (filehistory.go); bash changes do not.
func (e *Toolnexus) Rewind(session string, n int) (RewindResult, error) {
	if n < 1 {
		return RewindResult{}, errors.New("rewind: n must be 1 or more")
	}
	hist, err := e.store.Get(session)
	if err != nil {
		return RewindResult{}, err
	}
	var starts []int // index of each real user prompt
	for i, m := range hist {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "user" && !isToolResultMsg(mm) && !isHarnessNote(mm) {
			starts = append(starts, i)
		}
	}
	if n > len(starts) {
		return RewindResult{}, fmt.Errorf("rewind: this session has %d prompt(s), cannot go back %d", len(starts), n)
	}
	cut := starts[len(starts)-n]
	res := RewindResult{Prompt: promptText(hist[cut]), Removed: len(hist) - cut, Remaining: cut}
	if err := e.store.Save(session, hist[:cut]); err != nil {
		return RewindResult{}, err
	}
	var ferr error
	res.Restored, res.Skipped, ferr = e.fhist.restore(session, cut)
	if ferr != nil {
		logf("rewind: session %s: restoring files: %v", session, ferr)
	}
	e.anchors.set(session, anchor{}) // it described the dropped tail
	e.lastCtx.Delete(session)
	e.cmu.Lock() // the client rebuilds from the store on the next turn
	if sc := e.clients[session]; sc != nil {
		sc.close()
		delete(e.clients, session)
	}
	e.cmu.Unlock()
	return res, nil
}

// isToolResultMsg reports whether a user message only carries tool results
// (the anthropic dialect sends them as a user turn), so it is not a prompt.
func isToolResultMsg(m map[string]any) bool {
	blocks, ok := m["content"].([]any)
	if !ok {
		return false
	}
	for _, b := range blocks {
		if bm, ok := b.(map[string]any); ok && bm["type"] == "tool_result" {
			return true
		}
	}
	return false
}

// isHarnessNote reports whether a user message is a line a freehand harness
// added, not something the user typed: ToolNexus's "[meter] context ..."
// usage line and its "[harness] ..." notes. They reach the saved history, but
// they are not prompts to rewind to, export or name a session by.
func isHarnessNote(m map[string]any) bool {
	t := strings.TrimSpace(promptText(m))
	return strings.HasPrefix(t, "[meter] ") || strings.HasPrefix(t, "[harness] ")
}

// promptText is the text of a user message, for putting back in the composer.
func promptText(m any) string {
	mm, _ := m.(map[string]any)
	switch c := mm["content"].(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, b := range c {
			if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
				if t, _ := bm["text"].(string); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// queryRewind is /rewind [n]: go back n prompts (default 1).
func queryRewind(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	if session == "" {
		return "", errors.New("no session yet: nothing to rewind")
	}
	n := 1
	if a := strings.TrimSpace(arg); a != "" {
		v, err := strconv.Atoi(a)
		if err != nil || v < 1 {
			return "", errors.New("usage: /rewind [n]  (n = how many prompts to go back, 1 or more)")
		}
		n = v
	}
	p, err := e.ProviderFor(session)
	if err != nil {
		return "", err
	}
	if len(p.ACP) > 0 || len(p.Exec) > 0 {
		return "", fmt.Errorf("rewind needs an API model; this session runs %s (the agent owns its history)", p.label())
	}
	if ss := s.lookup(session); ss != nil {
		ss.mu.Lock()
		running := ss.active != nil
		ss.mu.Unlock()
		if running {
			return "", errors.New("rewind: a turn is running; cancel it first (esc)")
		}
	}
	res, err := e.Rewind(session, n)
	if err != nil {
		return "", err
	}
	if ss := s.lookup(session); ss != nil { // a re-attach must not redraw the dropped turns
		ss.mu.Lock()
		ss.buf, ss.bufBytes, ss.evicted = nil, 0, 0
		ss.past, ss.pastSet = nil, false
		ss.mu.Unlock()
	}
	return fmt.Sprintf("rewound %d prompt(s): %d messages removed, %d left. %s\n\nprompt: %s", n, res.Removed, res.Remaining, rewindFiles(e.root, res), res.Prompt), nil
}

// rewindFiles is the sentence of the rewind report about files.
func rewindFiles(root string, res RewindResult) string {
	out := "No files to restore (changes made by bash are not tracked)."
	if len(res.Restored) > 0 {
		out = fmt.Sprintf("Restored %d file(s): %s. Changes made by bash are not restored.", len(res.Restored), showPaths(root, res.Restored))
	}
	if len(res.Skipped) > 0 {
		out += fmt.Sprintf(" Not restored (larger than 2 MB, not a regular file, or the write failed): %s.", showPaths(root, res.Skipped))
	}
	return out
}
