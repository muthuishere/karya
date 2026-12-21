package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
)

// The exec provider protocol (docs/exec-provider.md), version 1.
//
// Karya runs the user's adapter once per turn, in the folder, and writes one
// "turn" line to its stdin. The adapter writes NDJSON events to stdout and
// exits. stdin stays open for answers to its asks; it is closed when the turn
// ends. stderr goes to the server log.
type execTurn struct {
	Type    string    `json:"type"` // "turn"
	V       int       `json:"v"`
	Session string    `json:"session"`
	Model   string    `json:"model"` // the part after "provider/"
	Mode    string    `json:"mode"`  // "default" (ask before acting) | "bypass"
	Cwd     string    `json:"cwd"`
	Prompt  string    `json:"prompt"`
	History []execMsg `json:"history"` // earlier turns of this session, oldest first
	State   string    `json:"state,omitempty"`
}

type execMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// execEvent is one stdout line.
type execEvent struct {
	Type string `json:"type"` // text | tool_call | tool_result | ask | usage | state | done | error
	Text string `json:"text,omitempty"`

	ID      string         `json:"id,omitempty"`
	Name    string         `json:"name,omitempty"`
	Args    map[string]any `json:"args,omitempty"`
	Output  string         `json:"output,omitempty"`
	IsError bool           `json:"is_error,omitempty"`

	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`

	Input      int `json:"input_tokens,omitempty"`
	Output2    int `json:"output_tokens,omitempty"`
	CacheRead  int `json:"cache_read,omitempty"`
	CacheWrite int `json:"cache_write,omitempty"`
	Context    int `json:"context_tokens,omitempty"` // the newest model call's prompt size; omitted = unknown

	State string `json:"state,omitempty"` // opaque; handed back next turn (e.g. the adapter's own session id)
	Error string `json:"error,omitempty"`
}

// offered reports whether answer is a choice the adapter gave (or a plain
// yes). With choices on offer, anything else the user typed is not consent:
// it goes back as ok:false, with their words in answer. An ask without
// choices is an open question and takes any text.
func offered(options []string, answer string) bool {
	if len(options) == 0 {
		return true
	}
	a := strings.ToLower(strings.TrimSpace(answer))
	switch a {
	case "yes", "y", "always", "a":
		return true
	}
	for _, o := range options {
		if strings.ToLower(strings.TrimSpace(o)) == a {
			return true
		}
	}
	return false
}

// execAnswer is written to stdin for an ask.
type execAnswer struct {
	Type   string `json:"type"` // "answer"
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Answer string `json:"answer"`
}

// UnmarshalJSON maps output_tokens (usage) and output (tool_result), which
// share no field.
func (e *execEvent) UnmarshalJSON(b []byte) error {
	type raw execEvent
	var r struct {
		raw
		OutputTokens int `json:"output_tokens"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	*e = execEvent(r.raw)
	e.Output2 = r.OutputTokens
	return nil
}

// execArgv is the adapter command with the mode's flags after the program
// name, the same rule as ACP agents, and ExecModelArgs last when the model
// isn't default.
func execArgv(p Provider, mode string) []string {
	extra := p.ACPModeArgs[0]
	if mode == ModeBypass {
		extra = p.ACPModeArgs[1]
	}
	argv := append(append([]string{p.Exec[0]}, extra...), p.Exec[1:]...)
	if p.Model != "" && p.Model != "default" {
		for _, a := range p.ExecModelArgs {
			argv = append(argv, strings.ReplaceAll(a, "{model}", p.Model))
		}
	}
	return argv
}

func (e *Toolnexus) runExec(ctx context.Context, session, prompt string, p Provider, h TurnHooks) <-chan tn.StreamEvent {
	if p.ExecText {
		return e.runExecText(ctx, session, prompt, p, h)
	}
	ch := make(chan tn.StreamEvent, 16)
	go func() {
		defer close(ch)
		fail := func(err error) { ch <- tn.StreamEvent{Type: "error", Err: err} }
		hist, err := e.store.Get(session)
		if err != nil {
			fail(err)
			return
		}
		mode := "default"
		if h.Mode == ModeBypass {
			mode = "bypass"
		}
		in := execTurn{Type: "turn", V: 1, Session: session, Model: p.Model, Mode: mode, Cwd: e.root, Prompt: prompt}
		in.State = e.execState(session, p.Ref)
		for _, m := range hist {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			c, _ := mm["content"].(string)
			if role == "user" { // text blocks too: a prompt that names images
				c = promptText(mm)
			}
			if (role == "user" || role == "assistant") && c != "" {
				in.History = append(in.History, execMsg{Role: role, Content: c})
			}
		}

		argv := execArgv(p, h.Mode)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = e.root
		cmd.Env = append(os.Environ(), p.ACPEnv...)
		cmd.Stderr = logWriter{prefix: "karyad: session " + session + ": exec " + p.label() + ": "}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			fail(err)
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			fail(err)
			return
		}
		if err := cmd.Start(); err != nil {
			fail(fmt.Errorf("%s: start %s: %w", p.label(), p.Exec[0], err))
			return
		}
		var wmu sync.Mutex
		write := func(v any) {
			b, _ := json.Marshal(v)
			wmu.Lock()
			stdin.Write(append(b, '\n'))
			wmu.Unlock()
		}
		write(in)

		var text strings.Builder
		state, done, failed := in.State, false, ""
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		for sc.Scan() {
			var ev execEvent
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				continue // not a protocol line; adapters may print noise
			}
			switch ev.Type {
			case "text":
				text.WriteString(ev.Text)
				ch <- tn.StreamEvent{Type: "text", Delta: ev.Text}
			case "tool_call":
				ch <- tn.StreamEvent{Type: "tool_call", ID: ev.ID, Name: ev.Name, Args: ev.Args}
			case "tool_result":
				ch <- tn.StreamEvent{Type: "tool_result", ID: ev.ID, Name: ev.Name, Output: ev.Output, IsError: ev.IsError}
			case "usage":
				if ev.Context > 0 {
					e.lastCtx.Store(session, ev.Context)
				}
				ch <- tn.StreamEvent{Type: "usage", Usage: &tn.Usage{PromptTokens: ev.Input, CompletionTokens: ev.Output2, CacheReadTokens: ev.CacheRead, CacheWriteTokens: ev.CacheWrite}}
			case "state":
				state = ev.State
			case "ask":
				go func(ev execEvent) { // keep reading while the user decides
					ans := execAnswer{Type: "answer", ID: ev.ID}
					if h.WaitFor != nil {
						opts := make([]any, len(ev.Options))
						for i, o := range ev.Options {
							opts[i] = o
						}
						a, _ := h.WaitFor(tn.Request{ID: "exec-" + ev.ID, Kind: "input", Prompt: ev.Question, Data: map[string]any{"options": opts}})
						ans.OK = a.Ok && offered(ev.Options, fmt.Sprint(a.Data["value"]))
						ans.Answer = fmt.Sprint(a.Data["value"])
					}
					write(ans)
				}(ev)
			case "error":
				failed = ev.Error
			case "done":
				done = true
			}
			if done || failed != "" {
				break
			}
		}
		stdin.Close()
		werr := cmd.Wait()
		switch {
		case ctx.Err() != nil:
			fail(ctx.Err())
			return
		case failed != "":
			fail(fmt.Errorf("%s: %s", p.label(), failed))
			return
		case !done:
			fail(fmt.Errorf("%s: adapter exited without done (%v)", p.label(), werr))
			return
		}
		msgs := append(hist, map[string]any{"role": "user", "content": e.promptContent(session, prompt)}, map[string]any{"role": "assistant", "content": text.String()})
		if state != in.State {
			e.setExecState(session, p.Ref, state)
		}
		if err := e.store.Save(session, msgs); err != nil {
			fail(err)
			return
		}
		ch <- tn.StreamEvent{Type: "done", Result: &tn.RunResult{Text: text.String(), Messages: msgs, Model: p.Model}}
	}()
	return ch
}

// Adapter state (e.g. its own session id) lives beside the transcript, in
// .karya/exec-state.json keyed by session and provider, so the transcript
// stays plain user/assistant messages any provider can read.
var execStateMu sync.Mutex

func (e *Toolnexus) execStateFile() string { return filepath.Join(e.root, ".karya", "exec-state.json") }

func (e *Toolnexus) readExecState() map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(e.execStateFile()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (e *Toolnexus) execState(session, ref string) string {
	execStateMu.Lock()
	defer execStateMu.Unlock()
	return e.readExecState()[session+" "+ref]
}

func (e *Toolnexus) setExecState(session, ref, state string) {
	execStateMu.Lock()
	defer execStateMu.Unlock()
	m := e.readExecState()
	if state == "" {
		delete(m, session+" "+ref)
	} else {
		m[session+" "+ref] = state
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	os.MkdirAll(filepath.Dir(e.execStateFile()), 0o700)
	os.WriteFile(e.execStateFile(), b, 0o600)
}

type logWriter struct{ prefix string }

func (w logWriter) Write(b []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		logf("%s%s", w.prefix, l)
	}
	return len(b), nil
}

var _ io.Writer = logWriter{}

// runExecText runs a plain CLI (format "text"): {prompt}, {model} and {cwd}
// are filled into its arguments, or the prompt goes to stdin when there is
// no {prompt}. Everything it prints is the answer; exit 0 is done. It can't
// ask, so permission is the CLI's own business (its own flags per mode, via
// askArgs/bypassArgs). Earlier turns are not sent: the CLI keeps its own
// memory, or none.
func (e *Toolnexus) runExecText(ctx context.Context, session, prompt string, p Provider, h TurnHooks) <-chan tn.StreamEvent {
	ch := make(chan tn.StreamEvent, 16)
	go func() {
		defer close(ch)
		fail := func(err error) { ch <- tn.StreamEvent{Type: "error", Err: err} }
		hist, err := e.store.Get(session)
		if err != nil {
			fail(err)
			return
		}
		argv := execArgv(p, h.Mode)
		usedPrompt := false
		r := strings.NewReplacer("{model}", p.Model, "{cwd}", e.root)
		for i, a := range argv {
			if i > 0 && strings.Contains(a, "{prompt}") {
				usedPrompt = true
				a = strings.ReplaceAll(a, "{prompt}", prompt)
			}
			if i > 0 {
				argv[i] = r.Replace(a)
			}
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = e.root
		cmd.Env = append(os.Environ(), p.ACPEnv...)
		var errTail tailBuffer
		cmd.Stderr = io.MultiWriter(logWriter{prefix: "karyad: session " + session + ": exec " + p.label() + ": "}, &errTail)
		if !usedPrompt {
			cmd.Stdin = strings.NewReader(prompt)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			fail(err)
			return
		}
		if err := cmd.Start(); err != nil {
			fail(fmt.Errorf("%s: start %s: %w", p.label(), argv[0], err))
			return
		}
		var text strings.Builder
		buf := make([]byte, 4096)
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				d := string(buf[:n])
				text.WriteString(d)
				ch <- tn.StreamEvent{Type: "text", Delta: d}
			}
			if rerr != nil {
				break
			}
		}
		werr := cmd.Wait()
		switch {
		case ctx.Err() != nil:
			fail(ctx.Err())
			return
		case werr != nil:
			msg := strings.TrimSpace(errTail.String())
			if msg == "" {
				msg = werr.Error()
			}
			fail(fmt.Errorf("%s: %s", p.label(), msg))
			return
		}
		msgs := append(hist, map[string]any{"role": "user", "content": e.promptContent(session, prompt)}, map[string]any{"role": "assistant", "content": text.String()})
		if err := e.store.Save(session, msgs); err != nil {
			fail(err)
			return
		}
		ch <- tn.StreamEvent{Type: "done", Result: &tn.RunResult{Text: text.String(), Messages: msgs, Model: p.Model}}
	}()
	return ch
}

// tailBuffer keeps the last 2 KB written to it (a failing CLI's stderr).
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
