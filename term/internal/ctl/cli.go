package ctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// Exit codes of `karya ctl`.
const (
	exitOK      = 0
	exitErr     = 1 // the UI refused or could not be reached
	exitUsage   = 2 // bad arguments, no or ambiguous target
	exitTimeout = 3 // wait: the condition was not met in time
)

// Usage is the `karya ctl` help text.
const Usage = `karya ctl <cmd> [--pid N | --session NAME|ID | --dir PATH] [args]
  drive a running karya terminal UI (the only one in this folder by default;
  --session takes a session name or id, or a unique prefix of either)
  list [--json]                 running UIs
  status [--json]               state, activity, queue, elapsed, usage (with its context parts), model, mode
  commands [--json]             the slash commands this UI accepts
  type TEXT                     type into the input box
  send [--queue] TEXT           type and submit (slash commands work);
                                --queue: only behind a running turn
  queue list|clear              prompts waiting behind the running turn
  key NAME...                   press keys: enter esc tab shift+tab up down ctrl+c ...
  menu [--json]                 the open picker, slash dropdown or permission prompt
  select TEXT|INDEX             choose an item in the open menu or prompt
  approve [--always] | deny     answer the pending permission prompt
  read [--json] [--lines N]     the screen as plain text, then the UI state
  wait idle|working|asking|error|menu|queue-empty|text:S [--timeout 120s]
                                exit 0 when met, 3 on timeout
  session [--json]              the current session's messages
  The socket is in ~/.karya/run, which only you can enter; never TCP.
  KARYA_CTL=off starts the UI without it.
`

type opts struct {
	pid     int
	session string
	queue   bool
	dir     string
	json    bool
	lines   int
	always  bool
	timeout time.Duration
	args    []string
}

func parse(args []string) (opts, error) {
	o := opts{timeout: 120 * time.Second}
	val := func(i *int, name string) (string, error) {
		a := args[*i]
		if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(k, "--") {
			return v, nil
		}
		if *i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", name)
		}
		*i++
		return args[*i], nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, _ := strings.Cut(a, "=")
		name = "--" + strings.TrimLeft(name, "-")
		if a == "--" {
			o.args = append(o.args, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			o.args = append(o.args, a)
			continue
		}
		switch name {
		case "--pid":
			v, err := val(&i, name)
			if err != nil {
				return o, err
			}
			if o.pid, err = strconv.Atoi(v); err != nil {
				return o, fmt.Errorf("--pid: %v", err)
			}
		case "--session":
			v, err := val(&i, name)
			if err != nil {
				return o, err
			}
			o.session = v
		case "--queue":
			o.queue = true
		case "--dir":
			v, err := val(&i, name)
			if err != nil {
				return o, err
			}
			o.dir = v
		case "--lines":
			v, err := val(&i, name)
			if err != nil {
				return o, err
			}
			if o.lines, err = strconv.Atoi(v); err != nil {
				return o, fmt.Errorf("--lines: %v", err)
			}
		case "--timeout":
			v, err := val(&i, name)
			if err != nil {
				return o, err
			}
			if o.timeout, err = time.ParseDuration(v); err != nil {
				return o, fmt.Errorf("--timeout: %v", err)
			}
		case "--json":
			o.json = true
		case "--always":
			o.always = true
		default:
			return o, fmt.Errorf("unknown flag %s (use -- before text that starts with -)", a)
		}
	}
	return o, nil
}

// canon is p as an absolute path with symlinks resolved.
func canon(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}

var errTarget = errors.New("target")

// pick chooses the UI: --pid, --dir, else the only one for the cwd.
func pick(o opts, all []Entry) (Entry, error) {
	describe := func(es []Entry) string {
		var b strings.Builder
		for _, e := range es {
			fmt.Fprintf(&b, "\n  --pid %d  %s  %s %s", e.PID, e.Folder, e.Name, e.Session)
		}
		return b.String()
	}
	if o.pid != 0 {
		for _, e := range all {
			if e.PID == o.pid {
				return e, nil
			}
		}
		return Entry{}, fmt.Errorf("%w: no karya UI with pid %d%s", errTarget, o.pid, describe(all))
	}
	if o.session != "" {
		var hit []Entry
		for _, e := range all { // an exact id or name wins over prefixes
			if e.Session == o.session || (e.Name != "" && e.Name == o.session) {
				hit = append(hit, e)
			}
		}
		if len(hit) == 0 {
			for _, e := range all {
				if (e.Session != "" && strings.HasPrefix(e.Session, o.session)) || (e.Name != "" && strings.HasPrefix(e.Name, o.session)) {
					hit = append(hit, e)
				}
			}
		}
		switch len(hit) {
		case 1:
			return hit[0], nil
		case 0:
			return Entry{}, fmt.Errorf("%w: no karya UI with session %q%s", errTarget, o.session, describe(all))
		}
		return Entry{}, fmt.Errorf("%w: session %q matches %d UIs; pick one with --pid:%s", errTarget, o.session, len(hit), describe(hit))
	}
	dir := o.dir
	if dir == "" {
		dir, _ = os.Getwd()
	}
	dir = canon(dir)
	var hit []Entry
	for _, e := range all {
		if canon(e.Folder) == dir {
			hit = append(hit, e)
		}
	}
	switch len(hit) {
	case 1:
		return hit[0], nil
	case 0:
		if len(all) == 0 {
			return Entry{}, fmt.Errorf("%w: no karya UI is running", errTarget)
		}
		return Entry{}, fmt.Errorf("%w: no karya UI in %s; running:%s", errTarget, dir, describe(all))
	}
	return Entry{}, fmt.Errorf("%w: %d karya UIs in %s; pick one with --pid:%s", errTarget, len(hit), dir, describe(hit))
}

// listWait is how long list waits for a UI's state. A UI answers in a few
// milliseconds; one that hangs is listed with the state "?".
const listWait = 500 * time.Millisecond

// statuses asks every UI for its state at the same time; nil is no answer.
func statuses(all []Entry) []json.RawMessage {
	out := make([]json.RawMessage, len(all))
	var wg sync.WaitGroup
	for i, e := range all {
		wg.Go(func() {
			if r, err := Call(e.Socket, Request{Cmd: "status"}, listWait); err == nil && r.OK {
				out[i] = r.Data
			}
		})
	}
	wg.Wait()
	return out
}

// Main runs `karya ctl` and returns the exit code.
func Main(args []string) int { return run(args, os.Stdout, os.Stderr) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, Usage)
		return exitOK
	}
	o, err := parse(args) // flags may come before or after the command
	if err != nil {
		fmt.Fprintln(stderr, "karya ctl:", err)
		return exitUsage
	}
	if len(o.args) == 0 {
		fmt.Fprint(stderr, Usage)
		return exitUsage
	}
	cmd := o.args[0]
	o.args = o.args[1:]
	all := List()
	if cmd == "list" {
		status := statuses(all)
		if o.json {
			out := []map[string]any{}
			for i, e := range all {
				row := map[string]any{}
				if status[i] != nil {
					json.Unmarshal(status[i], &row)
					delete(row, "screen")
				}
				eb, _ := json.Marshal(e)
				json.Unmarshal(eb, &row) // the registry's fields win
				out = append(out, row)
			}
			b, _ := json.MarshalIndent(out, "", "  ")
			fmt.Fprintln(stdout, string(b))
			return exitOK
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "PID\tFOLDER\tNAME\tSESSION\tSTATE\tMODEL\tSTARTED")
		for i, e := range all {
			st := State{State: "?"}
			if status[i] != nil {
				json.Unmarshal(status[i], &st)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", e.PID, e.Folder, e.Name, e.Session, st.State, st.Model, e.Started.Local().Format("2006-01-02 15:04:05"))
		}
		tw.Flush()
		return exitOK
	}
	needArg := map[string]bool{"type": true, "send": true, "key": true, "select": true, "wait": true}
	known := map[string]bool{"menu": true, "approve": true, "deny": true, "read": true, "session": true, "status": true, "commands": true, "queue": true}
	if !needArg[cmd] && !known[cmd] {
		fmt.Fprintf(stderr, "karya ctl: unknown command %q\n\n%s", cmd, Usage)
		return exitUsage
	}
	if needArg[cmd] && len(o.args) == 0 {
		fmt.Fprintf(stderr, "karya ctl %s: missing argument\n", cmd)
		return exitUsage
	}
	e, err := pick(o, all)
	if err != nil {
		fmt.Fprintln(stderr, "karya ctl:", strings.TrimPrefix(err.Error(), "target: "))
		return exitUsage
	}
	conn, err := Dial(e.Socket)
	if err != nil {
		fmt.Fprintf(stderr, "karya ctl %s: %v\n", cmd, err)
		return exitErr
	}
	defer conn.Close()
	call := func(req Request) (json.RawMessage, error) {
		r, err := conn.Call(req, 30*time.Second)
		if err != nil {
			return nil, err
		}
		if !r.OK {
			return nil, errors.New(r.Error)
		}
		return r.Data, nil
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "karya ctl %s: %v\n", cmd, err)
		return exitErr
	}
	switch cmd {
	case "type", "send", "select":
		if _, err := call(Request{Cmd: cmd, Arg: strings.Join(o.args, " "), Queue: o.queue}); err != nil {
			return fail(err)
		}
	case "key":
		for _, k := range o.args {
			if _, err := call(Request{Cmd: "key", Arg: k}); err != nil {
				return fail(err)
			}
		}
	case "approve", "deny":
		if _, err := call(Request{Cmd: "answer", Allow: cmd == "approve", Always: o.always}); err != nil {
			return fail(err)
		}
	case "menu":
		d, err := call(Request{Cmd: "menu"})
		if err != nil {
			return fail(err)
		}
		if o.json {
			fmt.Fprintln(stdout, string(d))
			break
		}
		var m Menu
		json.Unmarshal(d, &m)
		fmt.Fprintln(stdout, strings.TrimSpace(m.Kind+"  "+m.Title))
		for i, it := range m.Items {
			mark := "  "
			if i == m.Selected {
				mark = "> "
			}
			fmt.Fprintf(stdout, "%s%d  %s\n", mark, i, it)
		}
		if m.Loading {
			fmt.Fprintln(stdout, "  (loading)")
		}
	case "read":
		d, err := call(Request{Cmd: "read"})
		if err != nil {
			return fail(err)
		}
		var s State
		json.Unmarshal(d, &s)
		s.Screen = lastLines(s.Screen, o.lines)
		if o.json {
			b, _ := json.MarshalIndent(s, "", "  ")
			fmt.Fprintln(stdout, string(b))
			break
		}
		fmt.Fprintln(stdout, s.Screen)
		fmt.Fprintln(stdout, "---")
		printStatus(stdout, s)
	case "status":
		d, err := call(Request{Cmd: "status"})
		if err != nil {
			return fail(err)
		}
		var s State
		json.Unmarshal(d, &s)
		s.Screen = ""
		if o.json {
			b, _ := json.MarshalIndent(s, "", "  ")
			fmt.Fprintln(stdout, string(b))
			break
		}
		printStatus(stdout, s)
	case "commands":
		d, err := call(Request{Cmd: "commands"})
		if err != nil {
			return fail(err)
		}
		if o.json {
			fmt.Fprintln(stdout, string(d))
			break
		}
		var cs []struct{ Name, Args, Desc string }
		json.Unmarshal(d, &cs)
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		for _, c := range cs {
			fmt.Fprintf(tw, "%s %s\t%s\n", c.Name, c.Args, c.Desc)
		}
		tw.Flush()
	case "queue":
		sub := "list"
		if len(o.args) > 0 {
			sub = o.args[0]
		}
		if sub != "list" && sub != "clear" {
			fmt.Fprintln(stderr, "karya ctl queue: list or clear")
			return exitUsage
		}
		d, err := call(Request{Cmd: "queue", Arg: sub})
		if err != nil {
			return fail(err)
		}
		var q []string
		json.Unmarshal(d, &q)
		for i, p := range q {
			fmt.Fprintf(stdout, "%d  %s\n", i+1, p)
		}
	case "session":
		d, err := call(Request{Cmd: "session"})
		if err != nil {
			return fail(err)
		}
		if o.json {
			fmt.Fprintln(stdout, string(d))
			break
		}
		var msgs []struct{ Role, Text string }
		json.Unmarshal(d, &msgs)
		for _, m := range msgs {
			fmt.Fprintf(stdout, "[%s]\n%s\n\n", m.Role, m.Text)
		}
	case "wait":
		return wait(strings.Join(o.args, " "), o.timeout, call, stderr)
	}
	return exitOK
}

func printStatus(w io.Writer, s State) {
	fmt.Fprintf(w, "state: %s\n", s.State)
	if s.Activity != "" {
		fmt.Fprintf(w, "activity: %s (%ds)\n", s.Activity, s.ElapsedSec)
	}
	fmt.Fprintf(w, "mode: %s\nmodel: %s\nsession: %s %s\nmenu: %s\ninput: %s\n", s.Mode, s.Model, s.SessionName, s.Session, s.Menu, s.Input)
	if s.FellBackFrom != "" {
		fmt.Fprintf(w, "fell_back_from: %s\n", s.FellBackFrom)
	}
	fmt.Fprintf(w, "usage: in %d out %d context %d/%d\n", s.Usage.Input, s.Usage.Output, s.Usage.Context, s.Usage.Window)
	if len(s.Usage.Parts) > 0 {
		parts := make([]string, 0, len(s.Usage.Parts))
		for _, p := range s.Usage.Parts {
			parts = append(parts, fmt.Sprintf("%s ~%d", p.Name, p.Tokens))
		}
		fmt.Fprintf(w, "context parts: %s\n", strings.Join(parts, ", "))
	}
	if len(s.Running) > 0 {
		fmt.Fprintf(w, "running: %s\n", strings.Join(s.Running, ", "))
	}
	if len(s.Queue) > 0 {
		fmt.Fprintf(w, "queue: %d %q\n", len(s.Queue), s.Queue)
	}
	if s.Prompt != nil {
		fmt.Fprintf(w, "prompt: %s %q\n", s.Prompt.Text, s.Prompt.Options)
	}
	if s.LastError != "" {
		fmt.Fprintf(w, "error: %s\n", s.LastError)
	}
	if s.MCPUntrusted != "" {
		fmt.Fprintf(w, "mcp: %s\n", s.MCPUntrusted)
	}
	fmt.Fprintf(w, "last_assistant: %s\n", s.LastAssistant)
}

// State and Menu mirror the UI's replies (term/internal/ui CtlState, CtlMenu).
type State struct {
	Mode         string   `json:"mode"`
	Model        string   `json:"model"`
	FellBackFrom string   `json:"fell_back_from,omitempty"`
	Session      string   `json:"session"`
	SessionName  string   `json:"session_name"`
	Activity     string   `json:"activity,omitempty"`
	Running      []string `json:"running,omitempty"`
	Queue        []string `json:"queue"`
	ElapsedSec   int      `json:"elapsed_sec,omitempty"`
	Usage        struct {
		Input   int `json:"input"`
		Output  int `json:"output"`
		Context int `json:"context,omitempty"`
		Window  int `json:"window,omitempty"`
		Parts   []struct {
			Name   string `json:"name"`
			Tokens int    `json:"tokens"`
		} `json:"parts,omitempty"`
	} `json:"usage"`
	LastError    string `json:"last_error,omitempty"`
	MCPUntrusted string `json:"mcp_untrusted,omitempty"`
	Busy         bool   `json:"busy"`
	State        string `json:"state"`
	Input        string `json:"input"`
	Prompt       *struct {
		Text     string   `json:"text"`
		Options  []string `json:"options"`
		Selected int      `json:"selected"`
	} `json:"prompt,omitempty"`
	Menu          string `json:"menu"`
	LastAssistant string `json:"last_assistant"`
	Screen        string `json:"screen"`
}

type Menu struct {
	Kind     string   `json:"kind"`
	Title    string   `json:"title,omitempty"`
	Items    []string `json:"items"`
	Selected int      `json:"selected"`
	Loading  bool     `json:"loading,omitempty"`
	Filter   string   `json:"filter,omitempty"`
	Tabs     []string `json:"tabs,omitempty"`
	Tab      int      `json:"tab,omitempty"`
}

func lastLines(s string, n int) string {
	if n <= 0 {
		return s
	}
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// waitSlice bounds one wait request, so the UI soon forgets a ctl that was
// killed while it waited.
const waitSlice = 5 * time.Second

// wait returns when cond holds. The UI answers the moment it does; a UI
// started by a karya before v0.1.9 has no wait request and is polled.
func wait(cond string, timeout time.Duration, call func(Request) (json.RawMessage, error), stderr io.Writer) int {
	var check func() (bool, error)
	state := func() (State, error) {
		var s State
		d, err := call(Request{Cmd: "read"})
		if err == nil {
			err = json.Unmarshal(d, &s)
		}
		return s, err
	}
	switch {
	case cond == "idle" || cond == "working" || cond == "asking":
		check = func() (bool, error) {
			s, err := state()
			if err == nil && s.State == "error" && cond != "working" {
				return false, errors.New("the turn failed: " + s.LastError) // it will not get there
			}
			return err == nil && s.State == cond, err
		}
	case cond == "error":
		check = func() (bool, error) { s, err := state(); return err == nil && s.State == cond, err }
	case cond == "queue-empty":
		check = func() (bool, error) { s, err := state(); return err == nil && len(s.Queue) == 0, err }
	case cond == "menu":
		check = func() (bool, error) {
			var m Menu
			d, err := call(Request{Cmd: "menu"})
			if err == nil {
				err = json.Unmarshal(d, &m)
			}
			return err == nil && m.Kind != "none" && !m.Loading, err
		}
	case strings.HasPrefix(cond, "text:"):
		sub := strings.TrimPrefix(cond, "text:")
		check = func() (bool, error) { s, err := state(); return err == nil && strings.Contains(s.Screen, sub), err }
	default:
		fmt.Fprintf(stderr, "karya ctl wait: unknown condition %q (idle, working, asking, error, menu, queue-empty, text:SUBSTRING)\n", cond)
		return exitUsage
	}
	deadline := time.Now().Add(timeout)
	ask := func() (bool, error) {
		left := min(max(time.Until(deadline), 0), waitSlice)
		d, err := call(Request{Cmd: "wait", Arg: cond, WaitMS: int(left.Milliseconds())})
		var w Waited
		if err == nil {
			err = json.Unmarshal(d, &w)
		}
		return w.Met, err
	}
	old := false
	for {
		var ok bool
		var err error
		if !old {
			if ok, err = ask(); err != nil && err.Error() == `unknown command "wait"` {
				old = true
			}
		}
		if old {
			ok, err = check()
		}
		if err != nil {
			fmt.Fprintln(stderr, "karya ctl wait:", err)
			return exitErr
		}
		if ok {
			return exitOK
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "karya ctl wait: %s not met after %s\n", cond, timeout)
			return exitTimeout
		}
		pause := time.Millisecond // the UI itself waited
		if old {
			pause = 50 * time.Millisecond
		}
		time.Sleep(pause)
	}
}
