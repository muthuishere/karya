package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Position and Range are LSP's (0-based line, UTF-16 character).
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Diagnostic is one published problem.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity,omitempty"`
	Code     any    `json:"code,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

type publishParams struct {
	URI         string       `json:"uri"`
	Version     *int         `json:"version,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// FileDiagnostics are one file's current problems.
type FileDiagnostics struct {
	Path        string
	Diagnostics []Diagnostic
}

// SeverityName maps LSP severities 1–4; a missing one counts as an error.
func SeverityName(n int) string {
	switch n {
	case 2:
		return "Warning"
	case 3:
		return "Info"
	case 4:
		return "Hint"
	}
	return "Error"
}

// Manager routes files to servers by extension and collects the
// diagnostics each session is waiting for.
type Manager struct {
	root    string
	servers []*Server
	byExt   map[string]*Server

	mu       sync.Mutex
	awaiting map[string]map[string]bool         // session -> path -> no publish since the last edit (gates Wait)
	watching map[string]map[string]string       // session -> edited path -> last set delivered ("" = none since the edit)
	pending  map[string]map[string][]Diagnostic // session -> path -> fresh diagnostics, not yet shown
	signal   chan struct{}                      // closed and replaced on every delivery
	bg       sync.WaitGroup                     // background syncs (cold starts)
}

// NewManager builds one server per declared config; none is started.
func NewManager(root string, cfg Config) *Manager {
	m := &Manager{root: Canonical(root), byExt: map[string]*Server{},
		awaiting: map[string]map[string]bool{}, watching: map[string]map[string]string{},
		pending: map[string]map[string][]Diagnostic{},
		signal:  make(chan struct{})}
	for _, c := range cfg.Servers {
		s := newServer(c, m.root, m.published)
		m.servers = append(m.servers, s)
		for ext := range c.ExtensionToLanguage {
			m.byExt[ext] = s
		}
	}
	return m
}

// Root is the workspace folder (symlinks resolved).
func (m *Manager) Root() string { return m.root }

// SetStderr sends every server's stderr to w (default: discarded).
func (m *Manager) SetStderr(w io.Writer) {
	for _, s := range m.servers {
		s.stderr = w
	}
}

// SetBackoff sets the ContentModified retry base (500ms by default).
func (m *Manager) SetBackoff(d time.Duration) {
	for _, s := range m.servers {
		s.backoff = d
	}
}

// Available reports whether any declared server can be run.
func (m *Manager) Available() bool {
	for _, s := range m.servers {
		if s.cfg.Missing == "" {
			return true
		}
	}
	return false
}

// Servers lists name -> state, for status displays.
func (m *Manager) Servers() map[string]State {
	out := map[string]State{}
	for _, s := range m.servers {
		out[s.cfg.Name] = s.State()
	}
	return out
}

// serverFor is the server for path's extension, and the language id.
func (m *Manager) serverFor(path string) (*Server, string, error) {
	ext := filepath.Ext(path)
	s := m.byExt[ext]
	if s == nil {
		s = m.byExt[strings.ToLower(ext)]
		ext = strings.ToLower(ext)
	}
	if s == nil {
		var exts []string
		for e := range m.byExt {
			exts = append(exts, e)
		}
		sort.Strings(exts)
		return nil, "", fmt.Errorf("no language server handles %q files (configured: %s); declare one under \"lsp\" in ~/.karya/karya.json", ext, strings.Join(exts, " "))
	}
	return s, s.cfg.ExtensionToLanguage[ext], nil
}

// Handles reports whether a server is declared for path.
func (m *Manager) Handles(path string) bool {
	_, _, err := m.serverFor(path)
	return err == nil
}

// abs makes path absolute against the root and canonical.
func (m *Manager) abs(path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(m.root, path)
	}
	return Canonical(path)
}

// published is every server's publishDiagnostics: stale versions are
// dropped, and every session that edited the file gets the set. A session
// stays subscribed after the first publish, because servers publish in
// phases (parse errors first, type or check results later); a set equal to
// the one it last got is skipped.
func (m *Manager) published(s *Server, p publishParams) {
	path := URIToPath(p.URI)
	if path == "" {
		return
	}
	path = Canonical(path)
	if p.Version != nil && *p.Version < s.docVersion(PathToURI(path)) {
		return // for text the server no longer has
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := diagKey(p.Diagnostics)
	hit := false
	for session, w := range m.watching {
		last, ok := w[path]
		if !ok {
			continue
		}
		if m.awaiting[session][path] {
			delete(m.awaiting[session], path)
			hit = true
		}
		if last == key {
			continue
		}
		w[path] = key
		if m.pending[session] == nil {
			m.pending[session] = map[string][]Diagnostic{}
		}
		m.pending[session][path] = p.Diagnostics // an empty set clears what was there
		hit = true
	}
	if hit {
		close(m.signal)
		m.signal = make(chan struct{})
	}
}

// Edited tells the file's server that path changed on disk (didChange +
// didSave), after clearing what the session had pending for it. It
// returns true when the server was already running, so fresh diagnostics
// can be waited for; a cold server is started in the background and its
// diagnostics arrive with a later drain. Never blocks on a start.
func (m *Manager) Edited(ctx context.Context, session, path string) bool {
	s, lang, err := m.serverFor(path)
	if err != nil || !s.cfg.diagnostics() || s.cfg.Missing != "" || s.State() == StateError {
		return false
	}
	path = m.abs(path)
	m.mu.Lock()
	for _, pend := range m.pending {
		delete(pend, path) // every session's view of this file is now stale
	}
	m.mu.Unlock()
	register := func() {
		m.mu.Lock()
		if m.awaiting[session] == nil {
			m.awaiting[session] = map[string]bool{}
			m.watching[session] = map[string]string{}
		}
		m.awaiting[session][path] = true
		m.watching[session][path] = "" // whatever comes next is news, even the same problems
		m.mu.Unlock()
	}
	// Waiting starts now, so a caller can Wait across a cold start too; the
	// version check in published drops sets for the text before the change.
	register()
	if s.State() == StateRunning {
		return s.Sync(ctx, path, lang, true, register) == nil
	}
	m.bg.Add(1)
	go func() {
		defer m.bg.Done()
		bctx, cancel := context.WithTimeout(context.Background(), s.startupTimeout()+5*time.Second)
		defer cancel()
		_ = s.Sync(bctx, path, lang, true, register)
	}()
	return false
}

// Wait blocks until none of paths is still awaited by session, or d
// passes, or ctx ends.
func (m *Manager) Wait(ctx context.Context, session string, paths []string, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		m.mu.Lock()
		waiting := false
		for _, p := range paths {
			if m.awaiting[session][m.abs(p)] {
				waiting = true
			}
		}
		sig := m.signal
		m.mu.Unlock()
		if !waiting {
			return
		}
		select {
		case <-sig:
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// Drain returns and clears the session's fresh, non-empty diagnostics,
// sorted by path.
func (m *Manager) Drain(session string) []FileDiagnostics {
	m.mu.Lock()
	pend := m.pending[session]
	delete(m.pending, session)
	m.mu.Unlock()
	var out []FileDiagnostics
	for p, d := range pend {
		if len(d) > 0 {
			out = append(out, FileDiagnostics{Path: p, Diagnostics: d})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Forget drops a session's waits and pending sets (session closed).
func (m *Manager) Forget(session string) {
	m.mu.Lock()
	delete(m.awaiting, session)
	delete(m.watching, session)
	delete(m.pending, session)
	m.mu.Unlock()
}

// diagKey identifies a set for "same as last time" ("" is reserved for
// nothing delivered yet).
func diagKey(d []Diagnostic) string {
	b, _ := json.Marshal(d)
	return "d" + string(b)
}

// Close shuts every server down and kills its process group.
func (m *Manager) Close() {
	var wg sync.WaitGroup
	for _, s := range m.servers {
		wg.Add(1)
		go func() { defer wg.Done(); s.Shutdown() }()
	}
	wg.Wait()
	m.bg.Wait()
	for _, s := range m.servers {
		s.Shutdown() // a background start that finished after the first pass
	}
}

// FormatDiagnostics renders sets as the context block the model sees.
// Paths are shown relative to root when inside it.
func FormatDiagnostics(root string, sets []FileDiagnostics, maxPerFile int) string {
	if len(sets) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<diagnostics>\nThe language server reports these problems after the change:\n")
	for _, f := range sets {
		fmt.Fprintf(&b, "%s:\n", relTo(root, f.Path))
		ds := append([]Diagnostic(nil), f.Diagnostics...)
		sort.SliceStable(ds, func(i, j int) bool {
			si, sj := sev(ds[i].Severity), sev(ds[j].Severity)
			if si != sj {
				return si < sj
			}
			return ds[i].Range.Start.Line < ds[j].Range.Start.Line
		})
		for i, d := range ds {
			if maxPerFile > 0 && i == maxPerFile {
				fmt.Fprintf(&b, "  … %d more\n", len(ds)-i)
				break
			}
			src := ""
			if d.Source != "" {
				src = " [" + d.Source + "]"
			}
			fmt.Fprintf(&b, "  %d:%d %s: %s%s\n", d.Range.Start.Line+1, d.Range.Start.Character+1,
				SeverityName(d.Severity), strings.TrimSpace(d.Message), src)
		}
	}
	b.WriteString("</diagnostics>")
	return b.String()
}

func sev(n int) int {
	if n < 1 || n > 4 {
		return 1
	}
	return n
}

// relTo shows p relative to root when it is inside, else as is.
func relTo(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}
