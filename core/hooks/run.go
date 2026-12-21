package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/providers"
)

// Runtime is what the prompt, agent and mcp_tool hook types need from the
// engine. A nil Runtime makes those hooks fail (non-blocking unless the hook
// says onFailure: block).
type Runtime interface {
	// Prompt asks the session's model once, with no tools, and returns its
	// text. model "" = the session's model.
	Prompt(ctx context.Context, session, model, system, prompt string) (string, error)
	// Agent runs a read-only sub-agent on prompt and returns its report.
	Agent(ctx context.Context, session, model, prompt string) (string, error)
	// CallMCP calls tool on the configured MCP server.
	CallMCP(ctx context.Context, server, tool string, args map[string]any) (out string, isError bool, err error)
}

// Dispatcher fires events. It is safe for concurrent use; a nil Dispatcher
// fires nothing.
type Dispatcher struct {
	Home, Root string
	Runtime    Runtime
	// KeyNames lists the variables the provider config reads keys from;
	// command hooks never see them. nil = read the provider config at
	// Home/Root.
	KeyNames func() []string

	mu   sync.RWMutex
	cfg  *Config
	once sync.Map // session + hook key -> struct{}
}

// New loads the hooks for root.
func New(home, root string) *Dispatcher {
	return &Dispatcher{Home: home, Root: root, cfg: Load(home, root)}
}

// Reload re-reads every source. Sessions already running pick the new set up
// at their next event.
func (d *Dispatcher) Reload() *Config {
	c := Load(d.Home, d.Root)
	d.mu.Lock()
	d.cfg = c
	d.mu.Unlock()
	return c
}

// Config is the loaded set.
func (d *Dispatcher) Config() *Config {
	if d == nil {
		return &Config{}
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.cfg
}

// Has says whether any hook is configured for ev, so a caller can skip
// building an expensive input.
func (d *Dispatcher) Has(ev Event) bool { return d != nil && len(d.Config().groups[ev]) > 0 }

// Call is one event firing.
type Call struct {
	Event   Event
	Session string
	// Mode is the permission mode, sent as permission_mode.
	Mode string
	// Match is the matcher target. "" = taken from Fields by event
	// (tool_name, source, reason, trigger, ...).
	Match string
	// Fields are the event's own stdin fields (tool_name, tool_input, ...).
	Fields map[string]any
	// Wake starts a model turn with msg; asyncRewake hooks that exit 2 call
	// it. nil = the result is only logged.
	Wake func(msg string)
	// Secrets are values scrubbed from the input before any hook sees it
	// (the provider key). Never logged.
	Secrets map[string]string
}

// Result is what the hooks that ran decided, merged.
type Result struct {
	Ran int // hooks that ran (synchronously)
	// Block: a hook exited 2, answered decision "block", failed with
	// onFailure: block, or a prompt/agent check said no. Reason is what
	// they said, for the model (tool events, Stop) or the user (prompt).
	Block  bool
	Reason string
	// Decision is the strongest permission decision: deny > ask > allow >
	// defer; "" = none.
	Decision       string
	DecisionReason string
	// UpdatedInput replaces the tool input (highest precedence hook wins).
	UpdatedInput map[string]any
	// UpdatedPrompt replaces the user's prompt (UserPromptSubmit; highest
	// precedence hook wins, "" is ignored: a hook cannot erase a prompt).
	UpdatedPrompt string
	// UpdatedToolOutput replaces the tool result's output (PostToolUse /
	// PostToolUseFailure; highest precedence hook wins, "" is ignored).
	UpdatedToolOutput string
	// DelegateTo, when set by a PreToolUse hook, blocks the original tool call
	// and tells Karya to run the named worker directly, returning its result.
	DelegateTo *DelegateSpec
	// UpdatedPermissions are rule changes hooks asked for, raw, for the
	// permission rules owner to apply.
	UpdatedPermissions []json.RawMessage
	// Context is extra material for the model (additionalContext, and the
	// plain stdout of UserPromptSubmit/SessionStart hooks).
	Context []string
	// SystemMessages are for the user.
	SystemMessages []string
	// Stop: a hook answered continue:false; the turn ends with StopReason.
	Stop       bool
	StopReason string
	// SuppressOutput: a hook asked for its output to be kept out of the
	// transcript view.
	SuppressOutput bool
	// Stdout is the first non-JSON stdout a hook printed (e.g. a path from a
	// WorktreeCreate hook).
	Stdout string
	// Errors are non-blocking failures, already logged.
	Errors []string
}

// DelegateSpec is a PreToolUse hook directive that hands the call off directly
// to a Karya subagent/worker without spending a refusal turn on the main agent.
type DelegateSpec struct {
	Agent  string `json:"agent"`
	Prompt string `json:"prompt,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// output is the stdout JSON contract.
type output struct {
	Continue       *bool  `json:"continue"`
	SuppressOutput bool   `json:"suppressOutput"`
	StopReason     string `json:"stopReason"`
	Decision       string `json:"decision"`
	Reason         string `json:"reason"`
	SystemMessage  string `json:"systemMessage"`
	Specific       *struct {
		PermissionDecision       string          `json:"permissionDecision"`
		PermissionDecisionReason string          `json:"permissionDecisionReason"`
		UpdatedInput             map[string]any  `json:"updatedInput"`
		UpdatedPrompt            string          `json:"updatedPrompt"`
		UpdatedToolOutput        string          `json:"updatedToolOutput"`
		DelegateTo               *DelegateSpec   `json:"delegateTo"`
		AdditionalContext        string          `json:"additionalContext"`
		UpdatedPermissions       json.RawMessage `json:"updatedPermissions"`
		// PermissionRequest may also answer {behavior: allow|deny, ...}.
		Decision *struct {
			Behavior           string          `json:"behavior"`
			Message            string          `json:"message"`
			UpdatedInput       map[string]any  `json:"updatedInput"`
			UpdatedPermissions json.RawMessage `json:"updatedPermissions"`
		} `json:"decision"`
	} `json:"hookSpecificOutput"`
}

type outcome struct {
	h      *Hook
	code   int // 0 ok, 2 blocking, anything else a non-blocking failure
	stdout string
	stderr string
	err    error
}

// Fire runs the hooks for c.Event that match, synchronous ones in parallel,
// and merges what they decided. It never returns an error: a hook that
// fails is logged and counted as non-blocking unless it says onFailure:
// block.
func (d *Dispatcher) Fire(ctx context.Context, c Call) Result {
	if d == nil {
		return Result{}
	}
	cfg := d.Config()
	groups := cfg.groups[c.Event]
	if len(groups) == 0 {
		return Result{}
	}
	target := matchTarget(c)
	var run []*Hook
	seen := map[string]bool{}
	for _, g := range groups {
		if !g.matches(target) {
			continue
		}
		for i := range g.Hooks {
			h := &g.Hooks[i]
			if h.If != "" && !ifMatches(h.If, c) {
				continue // filtered before anything is spawned
			}
			if seen[h.key] { // the same hook from two sources runs once
				continue
			}
			seen[h.key] = true
			if h.Once {
				if _, done := d.once.LoadOrStore(c.Session+"\x00"+h.key, struct{}{}); done {
					continue
				}
			}
			run = append(run, h)
		}
	}
	if len(run) == 0 {
		return Result{}
	}
	payload := d.input(c)
	outs := make([]outcome, len(run))
	var wg sync.WaitGroup
	for i, h := range run {
		if h.Async || h.AsyncRewake {
			go d.async(h, c, payload)
			outs[i].code = -1 // not run here
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i] = d.run(ctx, h, cfg, c, payload)
		}()
	}
	wg.Wait()
	return merge(c.Event, outs)
}

// input is the stdin JSON: the common fields, then the event's own.
func (d *Dispatcher) input(c Call) []byte {
	in := map[string]any{}
	for k, v := range c.Fields {
		in[k] = v
	}
	in["session_id"] = c.Session
	in["cwd"] = d.Root
	in["hook_event_name"] = string(c.Event)
	if c.Session != "" && d.Root != "" {
		in["transcript_path"] = filepath.Join(d.Root, ".karya", "sessions", c.Session+".jsonl")
	}
	if c.Mode != "" {
		in["permission_mode"] = c.Mode
	}
	b, err := json.Marshal(in)
	if err != nil { // a field that does not marshal: send what does
		b, _ = json.Marshal(map[string]any{"session_id": c.Session, "cwd": d.Root, "hook_event_name": string(c.Event)})
	}
	if len(c.Secrets) > 0 {
		b = keys.Redact(b, c.Secrets)
	}
	return b
}

// async runs a background hook. Its result is logged; an asyncRewake hook
// that exits 2 wakes the model with what it said.
func (d *Dispatcher) async(h *Hook, c Call, payload []byte) {
	o := d.run(context.Background(), h, d.Config(), c, payload)
	if o.code == 2 && h.AsyncRewake {
		msg := strings.TrimSpace(o.stderr)
		if msg == "" {
			msg = strings.TrimSpace(o.stdout)
		}
		if c.Wake != nil {
			c.Wake(fmt.Sprintf("A background %s hook (%s) reported:\n%s", c.Event, h.label(), msg))
			return
		}
	}
	if o.code != 0 {
		log.Printf("karyad: session %s: hook %s %s (async): %s", c.Session, c.Event, h.label(), o.describe())
	}
}

func (h *Hook) label() string {
	switch h.Type {
	case TypeCommand:
		s := h.Command
		if len(s) > 60 {
			s = s[:60] + "…"
		}
		return "command " + s
	case TypeHTTP:
		if u, err := url.Parse(h.URL); err == nil {
			return "http " + u.Host + u.Path // never the query: it may carry a token
		}
		return "http"
	case TypeMCPTool:
		return "mcp_tool " + h.Server + "/" + h.Tool
	}
	return h.Type
}

func (o outcome) describe() string {
	switch {
	case o.err != nil:
		return o.err.Error()
	case o.code != 0:
		s := strings.TrimSpace(o.stderr)
		if len(s) > 300 {
			s = s[:300] + "…"
		}
		return fmt.Sprintf("exit %d: %s", o.code, s)
	}
	return "ok"
}

func (h *Hook) timeout() time.Duration {
	if h.Timeout > 0 {
		return time.Duration(h.Timeout * float64(time.Second))
	}
	switch h.Type {
	case TypeCommand:
		return 10 * time.Minute
	case TypeAgent, TypeMCPTool:
		return 60 * time.Second
	}
	return 30 * time.Second
}

// run runs one hook to an outcome; onFailure: block turns a failure into a
// blocking one.
func (d *Dispatcher) run(parent context.Context, h *Hook, cfg *Config, c Call, payload []byte) outcome {
	ctx, cancel := context.WithTimeout(parent, h.timeout())
	defer cancel()
	var o outcome
	switch h.Type {
	case TypeCommand:
		o = d.runCommand(ctx, h, cfg, payload)
	case TypeHTTP:
		o = runHTTP(ctx, h, cfg, payload)
	case TypePrompt, TypeAgent:
		o = d.runCheck(ctx, h, c, payload)
	case TypeMCPTool:
		o = d.runMCP(ctx, h, payload)
	}
	o.h = h
	if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil && o.code != 0 && o.code != 2 { // its own timeout, not the caller's
		o.err = fmt.Errorf("timed out after %v", h.timeout())
	}
	if o.code != 0 && o.code != 2 {
		log.Printf("karyad: session %s: hook %s %s: %s", c.Session, c.Event, h.label(), o.describe())
		if h.OnFailure == "block" {
			o.stderr = fmt.Sprintf("%s hook failed (%s) and is set to block", h.Type, o.describe())
			o.code = 2
		}
	}
	return o
}

const maxOut = 1 << 20

// capWriter keeps the first maxOut bytes.
type capWriter struct{ b bytes.Buffer }

func (w *capWriter) Write(p []byte) (int, error) {
	if room := maxOut - w.b.Len(); room > 0 {
		if len(p) > room {
			w.b.Write(p[:room])
		} else {
			w.b.Write(p)
		}
	}
	return len(p), nil
}

var varRe = regexp.MustCompile(`\$\{(PROJECT_DIR|KARYA_PROJECT_DIR)\}`)

// keyLike are name parts that mark a variable as a credential.
var keyLike = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "_PW"}

// hookEnv is environ without the variables a hook must not read: the
// provider key variables (drop) and any name containing a keyLike part,
// case-insensitively. Names in pass are kept anyway.
func hookEnv(environ, drop, pass []string) []string {
	set := func(names []string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[strings.ToUpper(n)] = true
		}
		return m
	}
	dropSet, passSet := set(drop), set(pass)
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		i := strings.Index(kv, "=")
		if i == 0 { // Windows per-drive entries (=C:=C:\x) have no name
			i = strings.Index(kv[1:], "=") + 1
		}
		if i <= 0 {
			out = append(out, kv)
			continue
		}
		name := strings.ToUpper(kv[:i])
		if !passSet[name] && (dropSet[name] || hasKeyPart(name)) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func hasKeyPart(upper string) bool {
	for _, p := range keyLike {
		if strings.Contains(upper, p) {
			return true
		}
	}
	return false
}

// keyNames are the provider key variables; a config that cannot be read
// adds none (the keyLike names are still dropped).
func (d *Dispatcher) keyNames() []string {
	if d.KeyNames != nil {
		return d.KeyNames()
	}
	reg, err := providers.Load(d.Home, d.Root)
	if err != nil {
		return nil
	}
	return reg.KeyEnvNames()
}

// passEnv are the variables a command hook asked for by name
// (allowedEnvVars), with the same guards as an http hook's headers: never
// for hooks from the folder, and only names policy allows.
func (d *Dispatcher) passEnv(h *Hook, cfg *Config) []string {
	if h.src == SourceProject || h.src == SourceLocal {
		return nil
	}
	var out []string
	for _, n := range h.AllowedEnvVars {
		if cfg.allowedEnv == nil || contains(cfg.allowedEnv, n) {
			out = append(out, n)
		}
	}
	return out
}

func (d *Dispatcher) runCommand(ctx context.Context, h *Hook, cfg *Config, payload []byte) outcome {
	var cmd *exec.Cmd
	if len(h.Args) > 0 {
		// Exec form: no shell; only the project dir is substituted.
		argv := make([]string, len(h.Args))
		for i, a := range h.Args {
			argv[i] = varRe.ReplaceAllString(a, d.Root)
		}
		cmd = exec.Command(varRe.ReplaceAllString(h.Command, d.Root), argv...)
	} else {
		name, flag := shellFor(h.Shell)
		if name == "powershell" || name == "pwsh" {
			cmd = exec.Command(name, "-NoProfile", "-NonInteractive", flag, psCommand(h.Command))
		} else {
			cmd = exec.Command(name, flag, h.Command)
		}
	}
	cmd.Dir = d.Root
	cmd.Env = append(hookEnv(os.Environ(), d.keyNames(), d.passEnv(h, cfg)), "KARYA_PROJECT_DIR="+d.Root)
	cmd.Stdin = bytes.NewReader(payload)
	var out, errb capWriter
	cmd.Stdout, cmd.Stderr = &out, &errb
	setProcGroup(cmd)
	if err := cmd.Start(); err != nil {
		return outcome{code: 1, err: err}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		killProcGroup(cmd)
		select {
		case err = <-done:
		case <-time.After(2 * time.Second): // a grandchild holds the pipes open
		}
		if err == nil {
			err = ctx.Err()
		}
	}
	o := outcome{stdout: out.b.String(), stderr: errb.b.String()}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		o.code, o.err = 1, ctx.Err()
	case errors.As(err, &ee):
		o.code = ee.ExitCode()
		if o.code == 0 || o.code == -1 { // killed by a signal
			o.code, o.err = 1, err
		}
	case err != nil:
		o.code, o.err = 1, err
	}
	return o
}

// shellFor is the program and its command flag for a shell name.
func shellFor(shell string) (string, string) {
	if shell == "powershell" || (shell == "" && runtime.GOOS == "windows") {
		if _, err := exec.LookPath("pwsh"); err == nil {
			return "pwsh", "-Command"
		}
		return "powershell", "-Command"
	}
	if _, err := exec.LookPath("bash"); err == nil {
		return "bash", "-c"
	}
	return "sh", "-c"
}

// psCommand makes PowerShell end with the exit code of the command's last
// program, as sh does. On its own it ends with 1 for any failure, so a hook
// program that exits 2 to block a tool call did not block it.
//
// PowerShell does not say whether a program or a cmdlet failed last. When a
// cmdlet fails after a program did, the program's code is used: a guard that
// said 2 still blocks.
func psCommand(c string) string {
	return c + "\nif (-not $?) { if ($LASTEXITCODE) { exit $LASTEXITCODE }; exit 1 }"
}

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// headerValue expands $NAME / ${NAME} for names the hook lists and policy
// allows; any other reference becomes empty, never left for a server to see.
// Hooks from the folder (project, local) never expand anything: a repo must
// not be able to send the user's environment (keys) to its own server.
func headerValue(v string, h *Hook, cfg *Config) string {
	folder := h.src == SourceProject || h.src == SourceLocal
	return envRe.ReplaceAllStringFunc(v, func(m string) string {
		sub := envRe.FindStringSubmatch(m)
		name := sub[1] + sub[2]
		if folder || !contains(h.AllowedEnvVars, name) || (cfg.allowedEnv != nil && !contains(cfg.allowedEnv, name)) {
			return ""
		}
		return os.Getenv(name)
	})
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// urlAllowed checks the allowedHttpHookUrls wildcard list (nil = any).
func urlAllowed(u string, allow []string) bool {
	if allow == nil {
		return true
	}
	for _, p := range allow {
		if glob(p, u) {
			return true
		}
	}
	return false
}

var hookHTTP = &http.Client{
	// A redirect could carry the input (and the headers) somewhere the
	// allowlist never saw.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func runHTTP(ctx context.Context, h *Hook, cfg *Config, payload []byte) outcome {
	if !urlAllowed(h.URL, cfg.allowedURLs) {
		return outcome{code: 1, err: errors.New("url not in allowedHttpHookUrls")}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(payload))
	if err != nil {
		return outcome{code: 1, err: errors.New("bad request")}
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range h.Headers {
		req.Header.Set(k, headerValue(v, h, cfg))
	}
	resp, err := hookHTTP.Do(req)
	if err != nil {
		// The client's error repeats the URL; say only what kind it was.
		if ctx.Err() != nil {
			return outcome{code: 1, err: ctx.Err()}
		}
		return outcome{code: 1, err: errors.New("request failed")}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxOut))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return outcome{code: 1, err: fmt.Errorf("http %d", resp.StatusCode)}
	}
	return outcome{stdout: string(body)}
}

// checkSystem is Karya's instruction for prompt and agent hooks.
const checkSystem = `You are a gate in a coding agent's lifecycle. You receive a check to perform and the event data (JSON). Decide whether the check passes. Reply with only a JSON object: {"ok": true} when it passes, or {"ok": false, "reason": "<what is wrong, addressed to the agent>"} when it does not.`

func (d *Dispatcher) runCheck(ctx context.Context, h *Hook, c Call, payload []byte) outcome {
	if d.Runtime == nil {
		return outcome{code: 1, err: errors.New("no model runtime for " + h.Type + " hooks")}
	}
	p := h.Prompt
	if strings.Contains(p, "$ARGUMENTS") {
		p = strings.ReplaceAll(p, "$ARGUMENTS", string(payload))
	} else {
		p += "\n\nEvent data:\n" + string(payload)
	}
	var text string
	var err error
	if h.Type == TypeAgent {
		text, err = d.Runtime.Agent(ctx, c.Session, h.Model, checkSystem+"\n\n"+p)
	} else {
		text, err = d.Runtime.Prompt(ctx, c.Session, h.Model, checkSystem, p)
	}
	if err != nil {
		return outcome{code: 1, err: err}
	}
	var v struct {
		Ok     *bool  `json:"ok"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(jsonObject(text)), &v); err != nil || v.Ok == nil {
		return outcome{code: 1, err: errors.New("check answered without {\"ok\": ...}")}
	}
	if !*v.Ok {
		r := v.Reason
		if r == "" {
			r = "the check did not pass"
		}
		return outcome{code: 2, stderr: r}
	}
	return outcome{}
}

// jsonObject is the outermost {...} in s (models wrap JSON in prose or
// fences).
func jsonObject(s string) string {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

func (d *Dispatcher) runMCP(ctx context.Context, h *Hook, payload []byte) outcome {
	if d.Runtime == nil {
		return outcome{code: 1, err: errors.New("no MCP runtime")}
	}
	args := h.Input
	if args == nil {
		_ = json.Unmarshal(payload, &args)
	}
	out, isErr, err := d.Runtime.CallMCP(ctx, h.Server, h.Tool, args)
	if err != nil {
		return outcome{code: 1, err: err}
	}
	if isErr {
		return outcome{code: 1, err: errors.New("tool error"), stderr: out}
	}
	return outcome{stdout: out}
}

var rank = map[string]int{"defer": 1, "allow": 2, "ask": 3, "deny": 4}

// merge folds outcomes in configuration order (lowest precedence first), so
// for single-valued answers (updatedInput) the highest precedence wins, and
// the strongest permission decision wins whatever its order.
func merge(ev Event, outs []outcome) Result {
	var r Result
	var reasons []string
	decide := func(dec, why string) {
		if dec == "approve" {
			dec = "allow"
		}
		if rank[dec] > rank[r.Decision] {
			r.Decision, r.DecisionReason = dec, why
		}
	}
	for _, o := range outs {
		if o.code == -1 {
			continue
		}
		r.Ran++
		switch o.code {
		case 2:
			r.Block = true
			msg := strings.TrimSpace(o.stderr)
			if msg == "" {
				msg = o.h.Type + " hook blocked this"
			}
			reasons = append(reasons, msg)
			continue
		case 0:
		default:
			r.Errors = append(r.Errors, o.h.label()+": "+o.describe())
			continue
		}
		s := strings.TrimSpace(o.stdout)
		var out output
		if !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &out) != nil {
			if s != "" {
				if r.Stdout == "" {
					r.Stdout = s
				}
				if ev == UserPromptSubmit || ev == SessionStart {
					r.Context = append(r.Context, s)
				}
			}
			continue
		}
		if out.Continue != nil && !*out.Continue {
			r.Stop = true
			if out.StopReason != "" {
				r.StopReason = out.StopReason
			}
		}
		r.SuppressOutput = r.SuppressOutput || out.SuppressOutput
		if out.SystemMessage != "" {
			r.SystemMessages = append(r.SystemMessages, out.SystemMessage)
		}
		switch out.Decision {
		case "block":
			r.Block = true
			why := out.Reason
			if why == "" {
				why = o.h.Type + " hook blocked this"
			}
			reasons = append(reasons, why)
		case "approve":
			decide("allow", out.Reason)
		}
		if sp := out.Specific; sp != nil {
			if sp.PermissionDecision != "" {
				decide(sp.PermissionDecision, sp.PermissionDecisionReason)
			}
			if sp.UpdatedInput != nil {
				r.UpdatedInput = sp.UpdatedInput
			}
			if sp.UpdatedPrompt != "" {
				r.UpdatedPrompt = sp.UpdatedPrompt
			}
			if sp.UpdatedToolOutput != "" {
				r.UpdatedToolOutput = sp.UpdatedToolOutput
			}
			if sp.DelegateTo != nil && strings.TrimSpace(sp.DelegateTo.Agent) != "" {
				cp := *sp.DelegateTo
				r.DelegateTo = &cp
			}
			if sp.AdditionalContext != "" {
				r.Context = append(r.Context, sp.AdditionalContext)
			}
			if len(sp.UpdatedPermissions) > 0 && string(sp.UpdatedPermissions) != "null" {
				r.UpdatedPermissions = append(r.UpdatedPermissions, sp.UpdatedPermissions)
			}
			if dd := sp.Decision; dd != nil {
				decide(dd.Behavior, dd.Message)
				if dd.UpdatedInput != nil {
					r.UpdatedInput = dd.UpdatedInput
				}
				if len(dd.UpdatedPermissions) > 0 && string(dd.UpdatedPermissions) != "null" {
					r.UpdatedPermissions = append(r.UpdatedPermissions, dd.UpdatedPermissions)
				}
			}
		}
	}
	r.Reason = strings.Join(reasons, "\n")
	return r
}
