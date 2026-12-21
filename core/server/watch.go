package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/muthuishere/karya/core/hooks"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Watch limits.
const (
	watchBodyCap = 1 << 20 // bytes read per poll
	maxWatches   = 32      // per server
)

// Minimum intervals (variables so tests can shorten them).
var (
	minFileEvery = 2 * time.Second
	minHTTPEvery = 10 * time.Second
	minEvery     = time.Minute     // every: shortest schedule
	cmdDebounce  = 2 * time.Second // command: lines arriving this close fire together
)

// WatchSpec is what a watch_add call asks for.
type WatchSpec struct {
	Kind   string        // "file" | "http" | "command" | "every"
	Target string        // path (relative to the folder), http(s) URL, or a shell command; unused for every
	Every  time.Duration // poll interval (raised to the minimum); the period for every
	Prompt string        // what to do when it fires
	Filter string        // command: only output lines matching this regexp count
	SendTo string        // "" = start a turn in this session; else an address to message instead
}

// WatchInfo describes a running watch.
type WatchInfo struct {
	ID, Session, Kind, Target, Prompt string
	Filter, SendTo                    string
	Every                             time.Duration
	Fired                             int
	LastChange                        time.Time
}

type watch struct {
	WatchInfo
	mode string
	stop context.CancelFunc
}

type watches struct {
	mu   sync.Mutex
	next int
	m    map[string]*watch
}

// snapshot is one poll's view of the target.
type snapshot struct {
	ok     bool // target readable
	status int  // http status
	sum    [32]byte
	body   string
	err    string
}

func (a snapshot) same(b snapshot) bool {
	return a.ok == b.ok && a.status == b.status && a.sum == b.sum
}

// AddWatch starts polling for session; on each change it injects a turn
// with what changed and spec.Prompt, in the permission mode the watch was
// created in.
func (s *Server) AddWatch(session, mode string, spec WatchSpec) (string, error) {
	switch spec.Kind {
	case "file":
		if spec.Every < minFileEvery {
			spec.Every = minFileEvery
		}
		if !filepath.IsAbs(spec.Target) && s.Root != "" {
			spec.Target = filepath.Join(s.Root, spec.Target)
		}
	case "http":
		if !strings.HasPrefix(spec.Target, "http://") && !strings.HasPrefix(spec.Target, "https://") {
			return "", errors.New("http watch needs an http(s) URL")
		}
		if spec.Every < minHTTPEvery {
			spec.Every = minHTTPEvery
		}
	case "command":
		if strings.TrimSpace(spec.Target) == "" {
			return "", errors.New("command watch needs a command")
		}
		if spec.Filter != "" {
			if _, err := regexp.Compile(spec.Filter); err != nil {
				return "", fmt.Errorf("filter: %w", err)
			}
		}
	case "every":
		if spec.Every < minEvery {
			spec.Every = minEvery
		}
	default:
		return "", fmt.Errorf("unknown watch kind %q (file, http, command or every)", spec.Kind)
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return "", errors.New("watch needs a prompt: what to do when it fires")
	}
	return s.startWatch("", session, mode, spec)
}

// startWatch registers and runs a watch; id "" assigns the next one.
func (s *Server) startWatch(id, session, mode string, spec WatchSpec) (string, error) {
	s.w.mu.Lock()
	if s.w.m == nil {
		s.w.m = map[string]*watch{}
	}
	if len(s.w.m) >= maxWatches {
		s.w.mu.Unlock()
		return "", fmt.Errorf("too many watches (max %d)", maxWatches)
	}
	if id == "" {
		s.w.next++
		id = fmt.Sprintf("w%d", s.w.next)
	}
	ctx, cancel := context.WithCancel(s.baseCtx)
	w := &watch{WatchInfo: WatchInfo{ID: id, Session: session, Kind: spec.Kind, Target: spec.Target, Prompt: spec.Prompt, Every: spec.Every, Filter: spec.Filter, SendTo: spec.SendTo}, mode: mode, stop: cancel}
	s.w.m[id] = w
	s.w.mu.Unlock()
	switch spec.Kind {
	case "command":
		go s.runCommand(ctx, w)
	case "every":
		go s.tick(ctx, w)
	default:
		go s.poll(ctx, w)
	}
	s.saveWatches()
	return id, nil
}

// Watches lists the watches of session ("" = all).
func (s *Server) Watches(session string) []WatchInfo {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	var out []WatchInfo
	for _, w := range s.w.m {
		if session == "" || w.Session == session {
			out = append(out, w.WatchInfo)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RemoveWatch stops a watch of session.
func (s *Server) RemoveWatch(session, id string) error {
	s.w.mu.Lock()
	w := s.w.m[id]
	if w == nil || (session != "" && w.Session != session) {
		s.w.mu.Unlock()
		return fmt.Errorf("no watch %q in this session", id)
	}
	w.stop()
	delete(s.w.m, id)
	s.w.mu.Unlock()
	s.saveWatches()
	return nil
}

// ActiveWatches reports whether any watch is running (keeps the server
// from idling out).
func (s *Server) activeWatches() int {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return len(s.w.m)
}

func (s *Server) poll(ctx context.Context, w *watch) {
	prev := s.look(ctx, w)
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cur := s.look(ctx, w)
		if ctx.Err() != nil {
			return
		}
		if cur.same(prev) {
			continue
		}
		prompt := changePrompt(w.WatchInfo, prev, cur)
		prev = cur
		s.fire(ctx, w, prompt)
	}
}

// fire starts a turn in the watch's session, or sends what it saw to
// another agent when the watch has SendTo (their reply comes back as a
// message).
func (s *Server) fire(ctx context.Context, w *watch, prompt string) {
	s.w.mu.Lock()
	w.Fired++
	w.LastChange = time.Now()
	s.w.mu.Unlock()
	if e, ok := s.engineReady().(*Toolnexus); ok && w.Kind == "file" {
		e.fireEvent(ctx, hooks.FileChanged, w.Session, map[string]any{"file_path": w.Target, "watch_id": w.ID})
	}
	if w.SendTo != "" {
		h := &Host{S: s, Session: w.Session, Mode: ModeDefault}
		if _, err := h.Send(ctx, w.SendTo, "", prompt); err != nil {
			log.Printf("karyad: session %s: watch %s could not message %s: %v", w.Session, w.ID, w.SendTo, err)
		}
		return
	}
	if _, err := s.Inject(w.Session, prompt, w.mode); err != nil {
		log.Printf("karyad: session %s: watch %s fired but no turn started: %v", w.Session, w.ID, err)
	}
}

// tick fires on a schedule (a loop): the same prompt every period.
func (s *Server) tick(ctx context.Context, w *watch) {
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.fire(ctx, w, fmt.Sprintf("[watch %s] scheduled run (%s).\n\nTask: %s", w.ID, now.Format(time.RFC3339), w.Prompt))
		}
	}
}

func (s *Server) look(ctx context.Context, w *watch) snapshot {
	var r io.Reader
	var sn snapshot
	switch w.Kind {
	case "file":
		f, err := os.Open(w.Target)
		if err != nil {
			sn.err = err.Error()
			return sn
		}
		defer f.Close()
		r = f
	case "http":
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, w.Target, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			sn.err = err.Error()
			return sn
		}
		defer resp.Body.Close()
		sn.status = resp.StatusCode
		r = resp.Body
	}
	b, err := io.ReadAll(io.LimitReader(r, watchBodyCap))
	if err != nil {
		sn.err = err.Error()
		return sn
	}
	sn.ok, sn.sum, sn.body = true, sha256.Sum256(b), string(b)
	return sn
}

// changePrompt tells the agent what changed and what it was asked to do.
func changePrompt(w WatchInfo, a, b snapshot) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[watch %s] %s %s changed.\n", w.ID, w.Kind, w.Target)
	switch {
	case !a.ok && b.ok:
		sb.WriteString("It is now available.\n")
	case a.ok && !b.ok:
		fmt.Fprintf(&sb, "It is no longer readable: %s\n", b.err)
	}
	if a.status != b.status {
		fmt.Fprintf(&sb, "HTTP status %d -> %d\n", a.status, b.status)
	}
	if b.ok {
		fmt.Fprintf(&sb, "Size %d -> %d bytes.\n%s", len(a.body), len(b.body), lineDiff(a.body, b.body, 4000))
	}
	fmt.Fprintf(&sb, "\nTask: %s", w.Prompt)
	return sb.String()
}

// lineDiff lists lines removed and added (as multisets), clipped to max
// bytes. Enough for an agent to see what changed without a full diff.
func lineDiff(a, b string, max int) string {
	count := map[string]int{}
	for _, l := range strings.Split(a, "\n") {
		count[l]++
	}
	var added []string
	for _, l := range strings.Split(b, "\n") {
		if count[l] > 0 {
			count[l]--
			continue
		}
		added = append(added, l)
	}
	var removed []string
	for _, l := range strings.Split(a, "\n") {
		if count[l] > 0 {
			count[l]--
			removed = append(removed, l)
		}
	}
	var sb strings.Builder
	for _, l := range removed {
		sb.WriteString("- " + l + "\n")
	}
	for _, l := range added {
		sb.WriteString("+ " + l + "\n")
	}
	out := sb.String()
	if len(out) > max {
		out = out[:max] + "…[diff truncated]\n"
	}
	return out
}
