package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/sysprompt"
)

// The system prompt is composed from named sections (core/sysprompt):
// the static part (e.system: behaviour, rules, tool guide, skills list) is
// the same for every session this server runs; the session part
// (environment, handover note, crossmem, registered sections, the user's
// append) is built when a session starts and pinned for its life. The
// pinned prompt is also written to .karya/prompts/<session>.json so a
// resume after a server restart sends the same bytes again.

// promptOptions are the user's prompt switches. Clients spawn karyad with a
// fixed command line, so they are environment variables, read when the
// engine is built:
//
//	KARYA_BARE_PROMPT=1                  prompt is only the folder and the date
//	KARYA_EXCLUDE_DYNAMIC_SECTIONS=1     session sections go in the first user message, not the system prompt
//	KARYA_SYSTEM_PROMPT[_FILE]           replaces the behaviour sections and project rules
//	KARYA_APPEND_SYSTEM_PROMPT[_FILE]    added after the session sections
//	KARYA_PROMPT_SNAPSHOT=off            do not save/replay the session prompt across restarts
type promptOptions struct {
	Bare           bool
	ExcludeDynamic bool
	Custom         string
	Append         string
	NoSnapshot     bool
}

func promptOptionsFromEnv() (promptOptions, error) {
	var o promptOptions
	o.Bare = envOn("KARYA_BARE_PROMPT")
	o.ExcludeDynamic = envOn("KARYA_EXCLUDE_DYNAMIC_SECTIONS")
	o.NoSnapshot = os.Getenv("KARYA_PROMPT_SNAPSHOT") == "off"
	var err error
	if o.Custom, err = textOrFile("KARYA_SYSTEM_PROMPT"); err != nil {
		return o, err
	}
	if o.Append, err = textOrFile("KARYA_APPEND_SYSTEM_PROMPT"); err != nil {
		return o, err
	}
	return o, nil
}

func envOn(name string) bool {
	switch strings.ToLower(os.Getenv(name)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// textOrFile reads NAME (the text) or NAME_FILE (a path); setting both is
// an error rather than a silent pick.
func textOrFile(name string) (string, error) {
	text, path := os.Getenv(name), os.Getenv(name+"_FILE")
	switch {
	case text != "" && path != "":
		return "", fmt.Errorf("%s and %s_FILE are both set; use one", name, name)
	case path != "":
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(text), nil
}

// staticPrompt is e.system for these options: the loaded default (or the
// user's replacement), then the generated tool guide and skills list.
func staticPrompt(o promptOptions, def, toolGuide, skills string) string {
	if o.Bare {
		return ""
	}
	base := def
	if o.Custom != "" {
		base = o.Custom
	}
	return base + toolGuide + skills
}

// promptState is the engine's prompt bookkeeping.
type promptState struct {
	opts    promptOptions
	mu      sync.Mutex
	extra   []sysprompt.Builder // AddSection: this engine only
	pending map[string][]string // Remind: session -> texts not yet delivered
}

// AddSection adds a session section for sessions started after the call,
// on this engine only (sysprompt.Register adds one for every engine). A
// later section with the same ID replaces the earlier one.
func (e *Toolnexus) AddSection(b sysprompt.Builder) {
	e.pr.mu.Lock()
	defer e.pr.mu.Unlock()
	for i := range e.pr.extra {
		if e.pr.extra[i].ID == b.ID {
			e.pr.extra[i] = b
			return
		}
	}
	e.pr.extra = append(e.pr.extra, b)
}

// sessionBuilders are the session sections in order: built-ins, sections
// registered for every engine, this engine's own, then the user's append.
func (e *Toolnexus) sessionBuilders() []sysprompt.Builder {
	bs := []sysprompt.Builder{
		{ID: "environment", Order: 10, Build: func(c sysprompt.Context) string { return loader.Environment(c.Root, c.Now) }},
		{ID: "handover", Order: 20, Build: func(c sysprompt.Context) string { return loadHandover(c.Root) }},
		{ID: "crossmem", Order: 30, Build: func(c sysprompt.Context) string {
			if c.Agent { // an agent keeps its own memory; other agents' transcripts distract it
				return ""
			}
			return strings.TrimPrefix(strings.TrimLeft(e.crossmemSection(), "\n"), "# "+sysprompt.Headings["crossmem"]+"\n")
		}},
	}
	seen := map[string]bool{}
	for _, b := range bs {
		seen[b.ID] = true
	}
	e.pr.mu.Lock()
	extra := append(sysprompt.Registered(), e.pr.extra...)
	e.pr.mu.Unlock()
	for _, b := range extra {
		if seen[b.ID] { // a built-in id cannot be shadowed
			continue
		}
		bs = append(bs, b)
	}
	sysprompt.SortBuilders(bs)
	return bs
}

// sessPrompt is a session's composed prompt. System goes in the request's
// system field; its first Static bytes are the part every session shares
// (the cache boundary; 0 = do not split). Context, set only when session
// sections are moved out of the system prompt, rides at the front of the
// first user message.
type sessPrompt struct {
	V           int       `json:"v"`
	System      string    `json:"system"`
	Static      int       `json:"static"`
	Context     string    `json:"context,omitempty"`
	Tools       string    `json:"tools_hash,omitempty"` // diagnostics only: the tool plan is not part of the snapshot
	Coordinator bool      `json:"coordinator,omitempty"`
	Hash        string    `json:"hash"`
	Created     time.Time `json:"created"`
	Source      string    `json:"-"` // "live" or "snapshot"
}

func (sp *sessPrompt) hash() string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00%s", sp.Static, sp.System, sp.Context)
	if sp.Coordinator {
		h.Write([]byte("\x00coordinator"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// composePrompt builds a session's prompt now.
func (e *Toolnexus) composePrompt(session string, p Provider) *sessPrompt {
	agent := len(p.ACP) > 0 || len(p.Exec) > 0
	coord := !agent && e.InCoordinatorMode(session)
	base := e.system
	if coord {
		base = coordinatorSystemPrompt()
	}
	now := time.Now()
	sp := &sessPrompt{V: 1, Created: now.UTC(), Source: "live", Coordinator: coord}
	if e.pr.opts.Bare && !coord {
		sp.System = sysprompt.Bare(e.root, now)
		sp.Hash = sp.hash()
		return sp
	}
	c := sysprompt.Context{Root: e.root, Session: session, Now: now, Agent: agent}
	secs := sysprompt.Build(e.sessionBuilders(), c)
	app := sysprompt.Section{ID: "append", Scope: sysprompt.Session, Body: e.pr.opts.Append}
	if err := sysprompt.Validate(secs); err != nil {
		log.Printf("karyad: session %s: prompt: %v", session, err)
	}
	// The session sections carry text Karya did not write (git log and
	// status, the handover note, other agents' records, memory pointers):
	// none of it may pose as Karya's reminder envelope.
	sess := sysprompt.Defang(sysprompt.Join(secs))
	tail := sess
	if e.pr.opts.ExcludeDynamic && !agent && sess != "" {
		// The session sections move to the first user message, so the
		// system prompt is the same for every session in this folder.
		sp.Context = sysprompt.Reminder("Context for this session, added by Karya (not typed by the user):\n\n" + sess)
		tail = ""
	}
	tail = joinNonEmpty(tail, app.Render())
	sp.System = joinNonEmpty(base, tail)
	if base != "" && tail != "" {
		sp.Static = len(base)
	}
	if tk := e.tk.Load(); tk != nil {
		var names []string
		for _, t := range tk.Tools() {
			names = append(names, t.Name)
		}
		sort.Strings(names)
		sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
		sp.Tools = hex.EncodeToString(sum[:8])
	}
	sp.Hash = sp.hash()
	return sp
}

func joinNonEmpty(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

// sessionPrompt is the pinned prompt for an API session: from memory, else
// the session's snapshot on disk (a resume after a restart), else composed
// now and saved. Agents (ACP, exec) and session-less calls get a fresh one.
func (e *Toolnexus) sessionPrompt(session string, p Provider) *sessPrompt {
	if session == "" || len(p.ACP) > 0 || len(p.Exec) > 0 {
		return e.composePrompt(session, p)
	}
	if v, ok := e.sys.Load(session); ok {
		return v.(*sessPrompt)
	}
	sp := e.loadSnapshot(session)
	if sp == nil {
		sp = e.composePrompt(session, p)
		e.saveSnapshot(session, sp)
	}
	v, _ := e.sys.LoadOrStore(session, sp)
	return v.(*sessPrompt)
}

// promptSnapshotPath is where a session's prompt is saved; "" for an id
// that is not a plain file name.
func promptSnapshotPath(root, session string) string {
	if session == "" || session != filepath.Base(session) || session == "." || session == ".." || strings.ContainsAny(session, `/\:`) {
		return ""
	}
	return filepath.Join(root, ".karya", "prompts", session+".json")
}

func (e *Toolnexus) loadSnapshot(session string) *sessPrompt {
	path := promptSnapshotPath(e.root, session)
	if e.pr.opts.NoSnapshot || path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var sp sessPrompt
	if json.Unmarshal(b, &sp) != nil || sp.V != 1 || sp.Hash != sp.hash() || sp.Static < 0 || sp.Static > len(sp.System) {
		log.Printf("karyad: session %s: its saved prompt is damaged; composing a new one", session)
		return nil
	}
	e.restoreCoordinatorFromSnapshot(session, sp.Coordinator)
	sp.Source = "snapshot"
	if live := e.composePrompt(session, Provider{}); live.Hash != sp.Hash {
		log.Printf("karyad: session %s: replaying its saved prompt (%s); a new session would differ in %s", session, sp.Created.Format(time.RFC3339), promptDiff(&sp, live))
	}
	return &sp
}

// promptDiff names the parts of two prompts that differ, for the log.
func promptDiff(a, b *sessPrompt) string {
	var d []string
	if a.System[:a.Static] != b.System[:b.Static] {
		d = append(d, "the static sections")
	}
	if a.System[a.Static:] != b.System[b.Static:] || a.Context != b.Context {
		d = append(d, "the session sections")
	}
	if a.Tools != b.Tools {
		d = append(d, "the tool list")
	}
	if len(d) == 0 {
		return "layout only"
	}
	return strings.Join(d, ", ")
}

func (e *Toolnexus) saveSnapshot(session string, sp *sessPrompt) {
	path := promptSnapshotPath(e.root, session)
	if e.pr.opts.NoSnapshot || path == "" {
		return
	}
	b, err := json.Marshal(sp)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		tmp := path + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = osfile.Rename(tmp, path)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("karyad: session %s: its prompt could not be saved: %v", session, err)
	}
}

// pinnedPrompt is the text session's prompt adds to every request (system
// plus moved context), or the static part when the session has none yet.
func (e *Toolnexus) pinnedPrompt(session string) string {
	if v, ok := e.sys.Load(session); ok && session != "" {
		sp := v.(*sessPrompt)
		return sp.System + sp.Context
	}
	if session != "" && e.InCoordinatorMode(session) {
		sp := e.composePrompt(session, Provider{})
		return sp.System + sp.Context
	}
	return e.system
}
