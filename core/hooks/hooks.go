// Package hooks runs the user's lifecycle hooks: programs, HTTP endpoints,
// model checks, read-only verifier agents and MCP tools that observe and
// steer the agent loop at fixed events (a tool about to run, a prompt
// submitted, the turn ending, compaction, ...).
//
// Hooks are configured under a "hooks" key in Karya's own settings files:
//
//	user     ~/.karya/karya.json
//	project  <folder>/.karya/karya.json        (needs the folder trusted)
//	local    <folder>/.karya/karya.local.json  (needs the folder trusted)
//	flag     the file named by $KARYA_SETTINGS
//	policy   the machine's managed settings file (PolicyPath)
//
// A cloned repo must not make Karya run a program without consent, so hooks
// from inside the folder (project and local) run only after the user trusts
// that exact set once (/hooks trust); any change to them withholds them again
// until re-trusted. The trust record lives in ~/.karya/hooks-trust.json.
//
// Callers fire events with Dispatcher.Fire; a nil Dispatcher fires nothing.
package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/muthuishere/karya/core/extensions"
	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/providers"
)

// Event is a lifecycle point hooks attach to.
type Event string

// Events. Karya fires the first group itself; the rest are here so other
// parts of Karya (worktrees, permissions, config watching) fire the same
// names through Fire.
const (
	PreToolUse         Event = "PreToolUse"
	PostToolUse        Event = "PostToolUse"
	PostToolUseFailure Event = "PostToolUseFailure"
	UserPromptSubmit   Event = "UserPromptSubmit"
	Stop               Event = "Stop"
	SessionStart       Event = "SessionStart"
	SessionEnd         Event = "SessionEnd"
	PreCompact         Event = "PreCompact"
	PostCompact        Event = "PostCompact"
	PermissionRequest  Event = "PermissionRequest"

	PostToolBatch       Event = "PostToolBatch"
	Notification        Event = "Notification"
	UserPromptExpansion Event = "UserPromptExpansion"
	StopFailure         Event = "StopFailure"
	SubagentStart       Event = "SubagentStart"
	SubagentStop        Event = "SubagentStop"
	PreModelSwitch      Event = "PreModelSwitch"
	PostModelSwitch     Event = "PostModelSwitch"
	PermissionDenied    Event = "PermissionDenied"
	Setup               Event = "Setup"
	TaskCreated         Event = "TaskCreated"
	TaskCompleted       Event = "TaskCompleted"
	ConfigChange        Event = "ConfigChange"
	WorktreeCreate      Event = "WorktreeCreate"
	WorktreeRemove      Event = "WorktreeRemove"
	InstructionsLoaded  Event = "InstructionsLoaded"
	CwdChanged          Event = "CwdChanged"
	FileChanged         Event = "FileChanged"
	DirectoryAdded      Event = "DirectoryAdded"
	MessageDisplay      Event = "MessageDisplay"
)

var (
	known = map[Event]bool{}
	all   []Event
)

// FiredEvents lists every event name, in a stable order.
func FiredEvents() []Event { return append([]Event(nil), all...) }

func init() {
	all = []Event{PreToolUse, PostToolUse, PostToolUseFailure, UserPromptSubmit, Stop,
		SessionStart, SessionEnd, PreCompact, PostCompact, PermissionRequest, PostToolBatch, Notification,
		UserPromptExpansion, StopFailure, SubagentStart, SubagentStop, PreModelSwitch, PostModelSwitch,
		PermissionDenied, Setup, TaskCreated, TaskCompleted, ConfigChange, WorktreeCreate, WorktreeRemove,
		InstructionsLoaded, CwdChanged, FileChanged, DirectoryAdded, MessageDisplay}
	for _, e := range all {
		known[e] = true
	}
	for _, e := range []Event{PreToolUse, PostToolUse, PostToolUseFailure, UserPromptSubmit, Stop, StopFailure,
		SessionStart, SessionEnd, PreCompact, PostCompact, PermissionRequest, SubagentStart, SubagentStop, Notification,
		PostToolBatch, MessageDisplay, UserPromptExpansion, PermissionDenied, PreModelSwitch, PostModelSwitch,
		Setup, InstructionsLoaded, ConfigChange, TaskCreated, TaskCompleted, FileChanged, WorktreeCreate, WorktreeRemove} {
		fires[e] = true
	}
}

// fires holds the events the server fires. The other known names
// (CwdChanged, DirectoryAdded) are accepted so a settings file written for
// them loads, but Karya works in one folder and never changes or adds a
// directory, so a hook on one never runs, and Load says so.
var fires = map[Event]bool{}

// Hook types.
const (
	TypeCommand = "command"
	TypeHTTP    = "http"
	TypePrompt  = "prompt"
	TypeAgent   = "agent"
	TypeMCPTool = "mcp_tool"
)

// Source is where a hook was configured, lowest precedence first.
type Source int

const (
	SourceUser Source = iota
	SourceProject
	SourceLocal
	SourceFlag
	SourcePolicy
)

func (s Source) String() string {
	return [...]string{"user", "project", "local", "flag", "policy"}[s]
}

// Hook is one entry of a matcher group.
type Hook struct {
	Type string `json:"type"`

	// command: run through a shell, or with Args as an argv (no shell).
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Shell   string   `json:"shell,omitempty"` // bash (default; sh when bash is missing) | powershell

	// http: POST the input JSON. Header values may use $NAME / ${NAME} for
	// env vars listed in AllowedEnvVars (and allowed by policy); nothing else
	// is expanded. A command hook runs without the provider key variables
	// and any *KEY* / *TOKEN* / *SECRET* / *PASSWORD* / *_PW* variable;
	// AllowedEnvVars names ones it gets anyway (not for folder hooks).
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	AllowedEnvVars []string          `json:"allowedEnvVars,omitempty"`

	// prompt / agent: $ARGUMENTS is replaced by the input JSON.
	Prompt string `json:"prompt,omitempty"`
	Model  string `json:"model,omitempty"`

	// mcp_tool: a tool of a configured MCP server. Input is passed as the
	// tool's arguments; empty means the hook input itself.
	Server string         `json:"server,omitempty"`
	Tool   string         `json:"tool,omitempty"`
	Input  map[string]any `json:"input,omitempty"`

	Timeout       float64 `json:"timeout,omitempty"` // seconds; 0 = the type's default
	If            string  `json:"if,omitempty"`      // Tool(pattern) filter, e.g. Bash(git *)
	OnFailure     string  `json:"onFailure,omitempty"`
	StatusMessage string  `json:"statusMessage,omitempty"`
	Once          bool    `json:"once,omitempty"`
	Async         bool    `json:"async,omitempty"`
	AsyncRewake   bool    `json:"asyncRewake,omitempty"`

	src Source
	key string // identity for dedup and once
}

// Group is a matcher and its hooks.
type Group struct {
	Matcher string `json:"matcher,omitempty"`
	Hooks   []Hook `json:"hooks"`

	src   Source
	names map[string]bool // a plain A|B list, lower-cased
	re    *regexp.Regexp
}

// settings is the part of a settings file this package reads.
type settings struct {
	Hooks                  map[string]json.RawMessage `json:"hooks"`
	DisableAllHooks        *bool                      `json:"disableAllHooks"`
	AllowManagedHooksOnly  *bool                      `json:"allowManagedHooksOnly"`
	AllowedHTTPHookURLs    []string                   `json:"allowedHttpHookUrls"`
	HTTPHookAllowedEnvVars []string                   `json:"httpHookAllowedEnvVars"`
}

// Config is a loaded, validated hook set.
type Config struct {
	groups      map[Event][]*Group
	allowedURLs []string // nil = any URL
	allowedEnv  []string // nil = whatever each hook lists
	// Sources are the files read, "path (source)".
	Sources []string
	// Problems are entries left out and why (bad entries, untrusted folder
	// hooks, policy guards). Shown by /hooks.
	Problems []string
	// Untrusted: the folder has hooks the user has not trusted yet.
	Untrusted bool
	folderSum string
}

// Count is the number of hooks configured for ev.
func (c *Config) Count(ev Event) int {
	n := 0
	for _, g := range c.groups[ev] {
		n += len(g.Hooks)
	}
	return n
}

// PolicyPath is the machine's managed settings file. Tests replace it.
var PolicyPath = func() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/Karya/managed-settings.json"
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "Karya", "managed-settings.json")
	}
	return "/etc/karya/managed-settings.json"
}

// LocalPath is the folder's uncommitted settings file.
func LocalPath(root string) string { return filepath.Join(root, ".karya", "karya.local.json") }

// TrustPath is where trusted folder hook sets are recorded.
func TrustPath(home string) string { return filepath.Join(home, ".karya", "hooks-trust.json") }

type sourceFile struct {
	src  Source
	path string
	s    *settings
}

// sourceErr is a settings file that exists but cannot be used.
type sourceErr struct {
	src  Source
	path string
	err  error
}

// readSources reads every settings source, lowest precedence first. Load and
// Trust both use it, so /hooks trust records exactly the folder set that Load
// withholds (project extensions included).
func readSources(home, root string) ([]sourceFile, []sourceErr) {
	var files []sourceFile
	var errs []sourceErr
	add := func(src Source, path string) {
		if path == "" {
			return
		}
		for _, f := range files { // ~ as the folder: one file, read once as user
			if sameFile(f.path, path) {
				return
			}
		}
		s, err := readSettings(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, sourceErr{src, path, err})
			}
			return
		}
		files = append(files, sourceFile{src, path, s})
	}
	// Extensions first (lowest precedence). A project extension's hooks are
	// folder hooks: they need the same trust.
	exts := extensions.Active(home, root)
	for i := len(exts) - 1; i >= 0; i-- {
		src := SourceUser
		if exts[i].Scope == extensions.ScopeProject {
			src = SourceProject
		}
		add(src, filepath.Join(exts[i].Dir, "karya.json"))
	}
	if home != "" {
		add(SourceUser, providers.GlobalPath(home))
	}
	if root != "" {
		add(SourceProject, providers.FolderPath(root))
		add(SourceLocal, LocalPath(root))
	}
	add(SourceFlag, os.Getenv("KARYA_SETTINGS"))
	add(SourcePolicy, PolicyPath())
	return files, errs
}

// Load reads every source. It never fails: a file that cannot be read or an
// entry that cannot be used is left out and listed in Problems.
// KARYA_HOOKS=off turns every hook off.
func Load(home, root string) *Config {
	c := &Config{groups: map[Event][]*Group{}}
	if os.Getenv("KARYA_HOOKS") == "off" {
		c.Problems = append(c.Problems, "KARYA_HOOKS=off: every hook is off")
		return c
	}
	files, errs := readSources(home, root)
	for _, e := range errs {
		c.Problems = append(c.Problems, fmt.Sprintf("%s (%s): %v", e.path, e.src, e.err))
	}

	// Folder hooks need the user's trust for exactly this set.
	c.folderSum = folderSum(files)
	trusted := c.folderSum == "" || isTrusted(home, root, c.folderSum)
	if !trusted {
		c.Untrusted = true
		c.Problems = append(c.Problems, "folder hooks (.karya/karya.json, .karya/karya.local.json) are not trusted yet and do not run: review them, then /hooks trust")
	}
	use := files[:0:0]
	for _, f := range files {
		if (f.src == SourceProject || f.src == SourceLocal) && !trusted {
			continue // neither its hooks nor its guards count
		}
		use = append(use, f)
		c.Sources = append(c.Sources, fmt.Sprintf("%s (%s)", f.path, f.src))
	}

	var policy *settings
	for _, f := range use {
		if f.src == SourcePolicy {
			policy = f.s
		}
	}
	if policy != nil && isTrue(policy.DisableAllHooks) {
		c.Problems = append(c.Problems, "policy disableAllHooks: every hook is off")
		return c
	}
	managedOnly := policy != nil && isTrue(policy.AllowManagedHooksOnly)
	// disableAllHooks below policy: the highest-precedence source that sets it.
	userOff := false
	for _, f := range use {
		if f.src != SourcePolicy && f.s.DisableAllHooks != nil {
			userOff = *f.s.DisableAllHooks
		}
	}
	// Guards: the highest-precedence source that sets one decides (files are
	// in precedence order, policy last).
	for _, f := range use {
		if f.s.AllowedHTTPHookURLs != nil {
			c.allowedURLs = f.s.AllowedHTTPHookURLs
		}
		if f.s.HTTPHookAllowedEnvVars != nil {
			c.allowedEnv = f.s.HTTPHookAllowedEnvVars
		}
	}

	for _, f := range use {
		if f.src != SourcePolicy && managedOnly {
			if len(f.s.Hooks) > 0 {
				c.Problems = append(c.Problems, fmt.Sprintf("%s (%s): hooks left out: policy allows managed hooks only", f.path, f.src))
			}
			continue
		}
		if f.src != SourcePolicy && userOff {
			continue
		}
		c.addHooks(f)
	}
	if userOff {
		c.Problems = append(c.Problems, "disableAllHooks: hooks outside policy are off")
	}
	return c
}

func (c *Config) addHooks(f sourceFile) {
	names := make([]string, 0, len(f.s.Hooks))
	for k := range f.s.Hooks {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		ev := Event(name)
		where := fmt.Sprintf("%s (%s) %s", f.path, f.src, name)
		if !known[ev] {
			c.Problems = append(c.Problems, where+": unknown event, left out")
			continue
		}
		if !fires[ev] {
			c.Problems = append(c.Problems, where+": Karya never fires this event (a session works in one folder), so this hook never runs")
		}
		var groups []*Group
		if err := json.Unmarshal(f.s.Hooks[name], &groups); err != nil {
			c.Problems = append(c.Problems, fmt.Sprintf("%s: %v, left out", where, err))
			continue
		}
		for i, g := range groups {
			if g == nil {
				continue
			}
			// An entry with any hook that cannot run is withheld whole: a
			// half-loaded guard is worse than a visibly missing one.
			if err := g.prepare(f.src); err != nil {
				c.Problems = append(c.Problems, fmt.Sprintf("%s[%d]: %v; entry withheld", where, i, err))
				continue
			}
			c.groups[ev] = append(c.groups[ev], g)
		}
	}
}

var plainMatcher = regexp.MustCompile(`^[A-Za-z0-9_\-|*]*$`)

func (g *Group) prepare(src Source) error {
	g.src = src
	m := strings.TrimSpace(g.Matcher)
	switch {
	case m == "" || m == "*":
	case plainMatcher.MatchString(m) && !strings.Contains(m, "*"):
		g.names = map[string]bool{}
		for _, n := range strings.Split(m, "|") {
			if n = strings.TrimSpace(n); n != "" {
				g.names[strings.ToLower(n)] = true
			}
		}
	default:
		re, err := regexp.Compile("(?i)^(?:" + m + ")$")
		if err != nil {
			return fmt.Errorf("matcher %q: %v", m, err)
		}
		g.re = re
	}
	if len(g.Hooks) == 0 {
		return errors.New("no hooks")
	}
	for i := range g.Hooks {
		h := &g.Hooks[i]
		if err := h.validate(); err != nil {
			return fmt.Errorf("hook %d: %v", i, err)
		}
		h.src = src
		b, _ := json.Marshal(h)
		sum := sha256.Sum256(b)
		h.key = hex.EncodeToString(sum[:8])
	}
	return nil
}

func (h *Hook) validate() error {
	switch h.Type {
	case TypeCommand:
		if strings.TrimSpace(h.Command) == "" {
			return errors.New("command hook without a command")
		}
		if h.Shell != "" && h.Shell != "bash" && h.Shell != "powershell" {
			return fmt.Errorf("shell %q: use bash or powershell", h.Shell)
		}
	case TypeHTTP:
		u, err := url.Parse(h.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("http hook url %q is not an http(s) URL", h.URL)
		}
	case TypePrompt, TypeAgent:
		if strings.TrimSpace(h.Prompt) == "" {
			return fmt.Errorf("%s hook without a prompt", h.Type)
		}
	case TypeMCPTool:
		if h.Server == "" || h.Tool == "" {
			return errors.New("mcp_tool hook needs server and tool")
		}
	case "":
		return errors.New("hook without a type")
	default:
		return fmt.Errorf("unknown hook type %q", h.Type)
	}
	if h.Timeout < 0 {
		return errors.New("negative timeout")
	}
	if h.OnFailure != "" && h.OnFailure != "continue" && h.OnFailure != "block" {
		return fmt.Errorf("onFailure %q: use continue or block", h.OnFailure)
	}
	if h.If != "" {
		if _, _, err := parseIf(h.If); err != nil {
			return err
		}
	}
	return nil
}

func readSettings(path string) (*settings, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s settings
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func isTrue(b *bool) bool { return b != nil && *b }

func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// folderSum fingerprints the folder's hook configuration (project + local
// hooks and guards); "" when the folder has none.
func folderSum(files []sourceFile) string {
	h := sha256.New()
	has := false
	for _, f := range files {
		if f.src != SourceProject && f.src != SourceLocal {
			continue
		}
		if len(f.s.Hooks) == 0 && f.s.DisableAllHooks == nil && f.s.AllowManagedHooksOnly == nil &&
			f.s.AllowedHTTPHookURLs == nil && f.s.HTTPHookAllowedEnvVars == nil {
			continue
		}
		has = true
		b, _ := json.Marshal(f.s) // map keys sorted: stable
		fmt.Fprintf(h, "%s\x00%s\x00", f.src, b)
	}
	if !has {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

var trustMu sync.Mutex

type trustFile struct {
	Folders map[string]string `json:"folders"` // absolute folder -> sha256 of its hook set
}

func readTrust(home string) trustFile {
	var t trustFile
	if b, err := os.ReadFile(TrustPath(home)); err == nil {
		_ = json.Unmarshal(b, &t)
	}
	if t.Folders == nil {
		t.Folders = map[string]string{}
	}
	return t
}

func absRoot(root string) string {
	if a, err := filepath.Abs(root); err == nil {
		return a
	}
	return root
}

func isTrusted(home, root, sum string) bool {
	if home == "" {
		return false
	}
	trustMu.Lock()
	defer trustMu.Unlock()
	return readTrust(home).Folders[absRoot(root)] == sum
}

// Trust records the folder's current hook set as trusted. It returns the
// number of folder hooks trusted (0: nothing to trust).
func Trust(home, root string) (int, error) {
	if home == "" {
		return 0, errors.New("no home directory")
	}
	files, errs := readSources(home, root)
	for _, e := range errs { // a folder file that cannot be read: nothing to vouch for
		if e.src == SourceProject || e.src == SourceLocal {
			return 0, fmt.Errorf("%s: %v", e.path, e.err)
		}
	}
	n := 0
	for _, f := range files {
		if f.src != SourceProject && f.src != SourceLocal {
			continue
		}
		for _, raw := range f.s.Hooks {
			var gs []Group
			if json.Unmarshal(raw, &gs) == nil {
				for _, g := range gs {
					n += len(g.Hooks)
				}
			}
		}
	}
	sum := folderSum(files)
	if sum == "" {
		return 0, nil
	}
	trustMu.Lock()
	defer trustMu.Unlock()
	t := readTrust(home)
	t.Folders[absRoot(root)] = sum
	b, _ := json.MarshalIndent(t, "", "  ")
	if err := os.MkdirAll(filepath.Dir(TrustPath(home)), 0o700); err != nil {
		return 0, err
	}
	tmp := TrustPath(home) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return 0, err
	}
	return n, osfile.Rename(tmp, TrustPath(home))
}
