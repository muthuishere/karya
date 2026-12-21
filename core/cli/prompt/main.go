// karya-p is the print client: one prompt, streamed answer, exit.
//
//	karya-p [--continue | --resume <id>] [--dir <path>] [--no-spawn] [--bypass]
//	        [--model <provider/model>] [--max-turns <n>] [--harness <mode>]
//	        [--output-format text|json|stream-json] "prompt"
//
// text (default): answer text to stdout, tool rows and notices to stderr.
// stream-json: every wire frame of this turn as one JSON line on stdout
// (core/wire/PROTOCOL.md), done last. json: one object when the turn ends
// (session, turn, status, error, text, tool_calls, usage). Exit 0 on
// done/ok, 1 on error (or lost connection), 2 on usage, 130 on cancel.
// Ctrl-C sends cancel and waits briefly for done; a second Ctrl-C exits.
// Asks are declined: -p is non-interactive and never approves anything. So in
// the default permission mode every tool that is not read-only is denied;
// --bypass runs the turn in bypass mode, where nothing asks.
package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/wire"
)

const (
	exitOK        = 0
	exitErr       = 1
	exitUsage     = 2
	exitCancelled = 130
)

type options struct {
	prompt   string
	cont     bool
	bypass   bool
	mode     string // default | plan | bypass
	resume   string
	dir      string
	noSpawn  bool
	format   string // text | json | stream-json
	harness  string // standard | freehand | codemode
	model    string // provider/model
	maxTurns int    // > 0 overrides the server's max-turns limit
	trustMCP bool   // start the folder's untrusted project MCP servers, without recording trust
}

// jsonResult is the --output-format json object.
type jsonResult struct {
	Session   string      `json:"session"`
	Turn      int64       `json:"turn"`
	Status    string      `json:"status"`
	Error     string      `json:"error,omitempty"`
	Text      string      `json:"text"`
	Final     string      `json:"final_output"` // the answer text; same as text
	ToolCalls []jsonCall  `json:"tool_calls"`
	Usage     *wire.Usage `json:"usage,omitempty"`
}

type jsonCall struct {
	ID      string          `json:"id"`
	Tool    string          `json:"tool"`
	Args    json.RawMessage `json:"args,omitempty"`
	IsError bool            `json:"is_error"`
	Output  string          `json:"output,omitempty"`
}

func parseArgs(args []string) (options, error) {
	var o options
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--continue" || a == "-c":
			o.cont = true
		case a == "--bypass":
			o.bypass = true
		case a == "--mode":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			o.mode = strings.ToLower(strings.TrimSpace(args[i]))
		case strings.HasPrefix(a, "--mode="):
			o.mode = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--mode=")))
		case a == "--output-format":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			o.format = args[i]
		case strings.HasPrefix(a, "--output-format="):
			o.format = strings.TrimPrefix(a, "--output-format=")
		case a == "--resume" || a == "-r" || a == "--dir":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			if a == "--dir" {
				o.dir = args[i]
			} else {
				o.resume = args[i]
			}
		case strings.HasPrefix(a, "--resume="):
			o.resume = strings.TrimPrefix(a, "--resume=")
		case strings.HasPrefix(a, "--dir="):
			o.dir = strings.TrimPrefix(a, "--dir=")
		case a == "--json": // short for --output-format json
			o.format = "json"
		case a == "--harness":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			o.harness = args[i]
		case strings.HasPrefix(a, "--harness="):
			o.harness = strings.TrimPrefix(a, "--harness=")
		case a == "--model":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			o.model = args[i]
		case strings.HasPrefix(a, "--model="):
			o.model = strings.TrimPrefix(a, "--model=")
		case a == "--max-turns":
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", a)
			}
			i++
			n, err := parsePositiveInt(args[i])
			if err != nil {
				return o, fmt.Errorf("--max-turns %q: %w", args[i], err)
			}
			o.maxTurns = n
		case strings.HasPrefix(a, "--max-turns="):
			v := strings.TrimPrefix(a, "--max-turns=")
			n, err := parsePositiveInt(v)
			if err != nil {
				return o, fmt.Errorf("--max-turns %q: %w", v, err)
			}
			o.maxTurns = n
		case a == "--no-spawn":
			o.noSpawn = true
		case a == "--trust-project-mcp":
			o.trustMCP = true
		case a == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			return o, fmt.Errorf("unknown flag %s", a)
		default:
			rest = append(rest, a)
		}
	}
	if o.cont && o.resume != "" {
		return o, errors.New("--continue and --resume are exclusive")
	}
	switch o.format {
	case "":
		o.format = "text"
	case "text", "json", "stream-json":
	default:
		return o, fmt.Errorf("--output-format %q: want text, json or stream-json", o.format)
	}
	if o.maxTurns == 0 {
		if v := strings.TrimSpace(os.Getenv("KARYA_MAX_TURNS")); v != "" {
			n, err := parsePositiveInt(v)
			if err != nil {
				return o, fmt.Errorf("KARYA_MAX_TURNS=%q: %w", v, err)
			}
			o.maxTurns = n
		}
	}
	o.prompt = strings.Join(rest, " ")
	if strings.TrimSpace(o.prompt) == "" {
		return o, errors.New("no prompt")
	}
	return o, nil
}

// trustProjectMCPEnv reports KARYA_TRUST_PROJECT_MCP=1 (the same switch the
// server reads at start; this covers a server that is already running).
func trustProjectMCPEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KARYA_TRUST_PROJECT_MCP"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func parsePositiveInt(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return 0, errors.New("want a positive integer")
	}
	return n, nil
}

// Main runs one prompt against the folder's server, starting it if needed.
func Main(args []string) int {
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt)
	intr := make(chan struct{}, 2)
	go func() {
		for range sig {
			intr <- struct{}{}
		}
	}()
	return run(context.Background(), args, os.Stdout, os.Stderr, intr, client.ExecSpawn)
}

// checkModes rejects an unknown --mode or --harness before any server is
// started, as a usage error (exit 2). The harness names are core/server's
// ParseHarness; the server checks them again.
func checkModes(o options) error {
	switch o.mode {
	case "", "default", "plan", "bypass":
	default:
		return fmt.Errorf("unknown --mode %q (want: default, plan, bypass)", o.mode)
	}
	switch strings.ToLower(strings.TrimSpace(o.harness)) {
	case "", "standard", "default", "karya", "freehand", "codemode", "code-mode", "code_mode", "cli":
	default:
		return fmt.Errorf("unknown harness %q (want: standard, freehand, codemode)", o.harness)
	}
	return nil
}

// run is main without process globals, so tests drive it in-process.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, intr <-chan struct{}, spawn client.SpawnFunc) int {
	o, err := parseArgs(args)
	if err == nil {
		err = checkModes(o)
	}
	if err != nil {
		fmt.Fprintf(stderr, "karya-p: %v\nusage: karya-p [--continue | --resume <id>] [--dir <path>] [--no-spawn] [--bypass] [--model <provider/model>] [--max-turns <n>] [--harness <mode>] [--trust-project-mcp] [--output-format text|json|stream-json] \"prompt\"\n", err)
		return exitUsage
	}
	if o.dir == "" {
		if o.dir, err = os.Getwd(); err != nil {
			fmt.Fprintf(stderr, "karya-p: %v\n", err)
			return exitErr
		}
	}
	if o.noSpawn {
		spawn = nil
	}
	conn, err := client.Ensure(ctx, o.dir, spawn, client.StartWait)
	if err != nil {
		fmt.Fprintf(stderr, "karya-p: %v\n", err)
		return exitErr
	}
	defer conn.Close() // detach; never cancels by itself

	mode := o.mode
	if o.bypass && mode != "plan" { // Plan Mode wins: --mode plan --bypass stays read-only
		mode = "bypass"
	}
	if mode == "default" {
		mode = ""
	}
	sess := o.resume
	if (o.harness != "" || o.model != "" || o.maxTurns > 0 || mode == "plan") && sess == "" && !o.cont {
		sess = fmt.Sprintf("p-%d", time.Now().UnixNano())
	}
	queryOut := func(name, text string) (string, error) {
		qSeq, err := conn.Send(wire.Frame{Kind: wire.KindQuery, Query: name, Session: sess, Text: text})
		if err != nil {
			return "", fmt.Errorf("send %s: %w", name, err)
		}
		for {
			f, err := conn.Recv()
			if err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			if f.Kind == wire.KindResult && f.ReplyTo == qSeq {
				if f.IsError {
					return "", fmt.Errorf("%s: %s", name, f.Output)
				}
				return f.Output, nil
			}
		}
	}
	sendQuery := func(name, text string) error { _, err := queryOut(name, text); return err }
	// A cloned repo's MCP servers (.mcp.json, opencode.json) start only once
	// trusted: say which were skipped, or start them when asked to.
	if o.trustMCP || trustProjectMCPEnv() {
		if err := sendQuery("mcp", "allow"); err != nil {
			fmt.Fprintf(stderr, "karya-p: --trust-project-mcp: %v\n", err)
			return exitErr
		}
	} else if note, err := queryOut("mcp_untrusted", ""); err == nil && note != "" { // an older server: no such query, nothing to say
		fmt.Fprintf(stderr, "karya-p: %s\n", note)
	}
	if o.harness != "" {
		if err := sendQuery("harness", o.harness); err != nil {
			fmt.Fprintf(stderr, "karya-p: %v\n", err)
			return exitErr
		}
	}
	if o.model != "" {
		if err := sendQuery("model", o.model); err != nil {
			fmt.Fprintf(stderr, "karya-p: %v\n", err)
			return exitErr
		}
	}
	if o.maxTurns > 0 {
		if err := sendQuery("max-turns", strconv.Itoa(o.maxTurns)); err != nil {
			fmt.Fprintf(stderr, "karya-p: %v\n", err)
			return exitErr
		}
	}
	if mode == "plan" {
		if err := sendQuery("plan", "on"); err != nil {
			fmt.Fprintf(stderr, "karya-p: %v\n", err)
			return exitErr
		}
	}
	submitSeq, err := conn.Send(wire.Frame{Kind: wire.KindSubmit, Prompt: o.prompt, Typed: true, Continue: o.cont, Session: sess, Mode: mode})
	if err != nil {
		fmt.Fprintf(stderr, "karya-p: send: %v\n", err)
		return exitErr
	}

	// One ordered channel: a read error must never overtake frames that
	// arrived before it.
	type event struct {
		f   wire.Frame
		err error
	}
	events := make(chan event, 64)
	go func() {
		for {
			f, err := conn.Recv()
			if err != nil {
				if wire.Recoverable(err) {
					fmt.Fprintf(stderr, "karya-p: skipped bad frame: %v\n", err)
					continue
				}
				events <- event{err: err}
				return
			}
			events <- event{f: f}
		}
	}()

	var (
		session   string
		turn      int64
		cancelled bool
		grace     <-chan time.Time
		lastNL    = true
		enc       = json.NewEncoder(stdout)
		res       = jsonResult{ToolCalls: []jsonCall{}}
		calls     = map[string]int{}
	)
	enc.SetEscapeHTML(false)
	// finish writes the json object (json format) and returns code.
	finish := func(code int, status, errMsg string) int {
		if o.format == "json" {
			res.Session, res.Turn, res.Status, res.Error = session, turn, status, errMsg
			res.Final = res.Text
			enc.Encode(res)
		}
		return code
	}
	endLine := func() {
		if !lastNL {
			fmt.Fprintln(stdout)
			lastNL = true
		}
	}
	for {
		select {
		case <-intr:
			if cancelled {
				endLine()
				fmt.Fprintln(stderr, "karya-p: interrupted")
				return finish(exitCancelled, wire.StatusCancelled, "interrupted")
			}
			cancelled = true
			// Idempotent on the server; without a session yet it targets this
			// connection's pending submit.
			conn.Send(wire.Frame{Kind: wire.KindCancel, Session: session, Turn: turn})
			grace = time.After(3 * time.Second)
		case <-grace:
			endLine()
			fmt.Fprintln(stderr, "karya-p: no done after cancel; detaching")
			return finish(exitCancelled, wire.StatusCancelled, "no done after cancel")
		case ev := <-events:
			if ev.err != nil {
				endLine()
				fmt.Fprintf(stderr, "karya-p: connection lost before done: %v\n", ev.err)
				return finish(exitErr, wire.StatusError, "connection lost: "+ev.err.Error())
			}
			f := ev.f
			if f.Kind == wire.KindDone && f.ReplyTo != 0 && f.ReplyTo != submitSeq {
				continue // a rejection of someone else's submit
			}
			mine := f.Kind == wire.KindDone && f.ReplyTo == submitSeq
			if f.Kind == wire.KindQueued {
				if f.ReplyTo == submitSeq {
					session, turn = f.Session, f.Turn // ours: wait for that turn
					if f.Position > 0 {               // position 0 = our turn starting now, not a wait
						fmt.Fprintf(stderr, "karya-p: queued behind the running turn (position %d)\n", f.Position)
					}
				}
				continue
			}
			if f.Session != "" && session == "" {
				session = f.Session
			}
			if f.Turn != 0 && turn == 0 && !mine {
				turn = f.Turn
			}
			if turn != 0 && f.Turn != 0 && f.Turn != turn && !mine {
				continue // another turn of this session (ahead of ours in the queue)
			}
			if o.format == "stream-json" {
				f.Token = ""
				enc.Encode(f)
			}
			switch f.Kind {
			case wire.KindText:
				res.Text += f.Text
				if o.format == "text" {
					io.WriteString(stdout, f.Text)
					if f.Text != "" {
						lastNL = strings.HasSuffix(f.Text, "\n")
					}
				}
			case wire.KindToolCall:
				calls[f.ID] = len(res.ToolCalls)
				res.ToolCalls = append(res.ToolCalls, jsonCall{ID: f.ID, Tool: f.Tool, Args: f.Args})
				endLine()
				fmt.Fprintf(stderr, "-> %s %s\n", f.Tool, clip(string(f.Args), 120))
			case wire.KindToolResult:
				if i, ok := calls[f.ID]; ok {
					res.ToolCalls[i].IsError, res.ToolCalls[i].Output = f.IsError, truncate(f.Output, 4000)
				}
				state := "ok"
				if f.IsError {
					state = "error: " + clip(firstLine(f.Output), 120)
				}
				fmt.Fprintf(stderr, "<- %s %s\n", f.Tool, state)
			case wire.KindAsk:
				endLine()
				fmt.Fprintf(stderr, "? %s -- declined (karya-p is non-interactive)\n", f.Question)
				conn.Send(wire.Frame{Kind: wire.KindAnswer, Session: f.Session, Turn: f.Turn, ID: f.ID, Answer: "no"})
			case wire.KindCompacted:
				fmt.Fprintf(stderr, "~ context compacted (%d -> %d tokens)\n", f.TokensBefore, f.TokensAfter)
			case wire.KindNotice:
				endLine()
				fmt.Fprintf(stderr, "karya-p: %s\n", f.Text)
			case wire.KindUsage:
				res.Usage = f.Usage
			case wire.KindTodo:
				// no screen to draw it on
			case wire.KindDone:
				if !mine && turn != 0 && f.Turn != 0 && f.Turn != turn {
					continue // not our turn
				}
				endLine()
				if session != "" {
					fmt.Fprintf(stderr, "session %s\n", session)
				}
				switch f.Status {
				case wire.StatusOK:
					return finish(exitOK, f.Status, "")
				case wire.StatusCancelled:
					return finish(exitCancelled, f.Status, "")
				default:
					msg := f.Error
					if msg == "" {
						msg = f.Status
					}
					fmt.Fprintf(stderr, "karya-p: %s\n", msg)
					return finish(exitErr, f.Status, msg)
				}
			}
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// truncate keeps the first n bytes, newlines intact.
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
