// Package thread implements `karya thread list|spawn|send|read|watch|stop|archive`,
// driving persistent session threads headlessly against a running karyad over
// the authenticated wire protocol.
package thread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

// Main runs `karya thread <subcommand> ...` and returns the exit code.
func Main(args []string) int {
	return run(args, os.Stdout, os.Stderr, client.ExecSpawn)
}

func run(args []string, stdout, stderr io.Writer, spawn client.SpawnFunc) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	sub := args[0]
	var (
		dir             string
		session         string
		asJSON          bool
		noSpawn         bool
		foreground      bool
		name            string
		agent           string
		style           string
		isolation       string
		model           string
		harness         string
		mode            string
		tail            int
		includeArchived = true
		rest            []string
	)
	for i := 1; i < len(args); i++ {
		a := args[i]
		nextVal := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--json":
			asJSON = true
		case a == "--no-spawn":
			noSpawn = true
		case a == "--foreground" || a == "--fg":
			foreground = true
		case a == "--background=false":
			foreground = true
		case a == "--background=true" || a == "--background":
			foreground = false
		case a == "--dir":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			dir = v
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		case a == "--session" || a == "-s":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			session = v
		case strings.HasPrefix(a, "--session="):
			session = strings.TrimPrefix(a, "--session=")
		case a == "--name":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			name = v
		case strings.HasPrefix(a, "--name="):
			name = strings.TrimPrefix(a, "--name=")
		case a == "--agent":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			agent = v
		case strings.HasPrefix(a, "--agent="):
			agent = strings.TrimPrefix(a, "--agent=")
		case a == "--style":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			style = v
		case strings.HasPrefix(a, "--style="):
			style = strings.TrimPrefix(a, "--style=")
		case a == "--isolation":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			isolation = v
		case strings.HasPrefix(a, "--isolation="):
			isolation = strings.TrimPrefix(a, "--isolation=")
		case a == "--model":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			model = v
		case strings.HasPrefix(a, "--model="):
			model = strings.TrimPrefix(a, "--model=")
		case a == "--harness":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			harness = v
		case strings.HasPrefix(a, "--harness="):
			harness = strings.TrimPrefix(a, "--harness=")
		case a == "--bypass":
			mode = "bypass"
		case a == "--tail":
			v, err := nextVal()
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: %v\n", err)
				return 2
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				fmt.Fprintf(stderr, "karya thread: invalid --tail %q\n", v)
				return 2
			}
			tail = n
		case a == "--active":
			includeArchived = false
		case a == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "karya thread: unknown flag %s\n", a)
			return 2
		default:
			rest = append(rest, a)
		}
	}

	if dir == "" {
		dir, _ = os.Getwd()
	}
	anySession := session == "" // then an id is looked up in the folder's other sessions too
	if anySession {
		session = "default"
	}
	if noSpawn {
		spawn = nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := client.Ensure(ctx, dir, spawn, client.StartWait)
	if err != nil {
		fmt.Fprintf(stderr, "karya thread: %v\n", err)
		return 1
	}
	defer conn.Close()

	if sub == "watch" {
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "karya thread watch: requires <thread-id>")
			return 2
		}
		// The read finds the thread's session, or says that there is no such thread.
		raw, err := callThreadOp(conn, session, server.ThreadOpRequest{Op: "read", From: "cli", AnySession: anySession, Args: map[string]any{"thread": rest[0], "tail": 1}})
		if err != nil {
			fmt.Fprintf(stderr, "karya thread watch: %v\n", err)
			return 1
		}
		var resp server.ThreadOpResponse
		if json.Unmarshal([]byte(raw), &resp) == nil && resp.Thread != nil && resp.Thread.Session != "" {
			session = resp.Thread.Session
		}
		return watchThread(conn, session, rest[0], asJSON, stdout, stderr)
	}

	opReq := server.ThreadOpRequest{Op: sub, Mode: mode, From: "cli", Typed: true, AnySession: anySession, Args: map[string]any{}}
	switch sub {
	case "list":
		opReq.Args["include_archived"] = includeArchived
	case "spawn":
		prompt := strings.TrimSpace(strings.Join(rest, " "))
		if prompt == "" {
			fmt.Fprintln(stderr, "karya thread spawn: requires a prompt")
			return 2
		}
		opReq.Args["prompt"] = prompt
		opReq.Args["background"] = !foreground
		if name != "" {
			opReq.Args["name"] = name
		}
		if agent != "" {
			opReq.Args["agent"] = agent
		}
		if style != "" {
			opReq.Args["style"] = style
		}
		if isolation != "" {
			opReq.Args["isolation"] = isolation
		}
		if model != "" {
			opReq.Args["model"] = model
		}
		if harness != "" {
			opReq.Args["harness"] = harness
		}
	case "send":
		if len(rest) < 2 {
			fmt.Fprintln(stderr, "karya thread send: requires <thread> <prompt>")
			return 2
		}
		opReq.Args["thread"] = rest[0]
		opReq.Args["prompt"] = strings.Join(rest[1:], " ")
		opReq.Args["background"] = !foreground
	case "read":
		if len(rest) < 1 {
			fmt.Fprintln(stderr, "karya thread read: requires <thread>")
			return 2
		}
		opReq.Args["thread"] = rest[0]
		if tail > 0 {
			opReq.Args["tail"] = tail
		}
	case "stop", "interrupt", "archive":
		if len(rest) < 1 {
			fmt.Fprintf(stderr, "karya thread %s: requires <thread>\n", sub)
			return 2
		}
		opReq.Args["thread"] = rest[0]
	default:
		fmt.Fprintf(stderr, "karya thread: unknown subcommand %q\n%s", sub, usage)
		return 2
	}

	raw, err := callThreadOp(conn, session, opReq)
	if err != nil {
		if asJSON && raw != "" {
			fmt.Fprintln(stdout, raw)
		} else {
			fmt.Fprintf(stderr, "karya thread %s: %v\n", sub, err)
		}
		return 1
	}
	if asJSON {
		fmt.Fprintln(stdout, raw)
		return 0
	}
	var resp server.ThreadOpResponse
	if json.Unmarshal([]byte(raw), &resp) == nil && resp.Output != "" {
		fmt.Fprintln(stdout, resp.Output)
	} else {
		fmt.Fprintln(stdout, raw)
	}
	return 0
}

func callThreadOp(conn *client.Conn, session string, req server.ThreadOpRequest) (string, error) {
	b, _ := json.Marshal(req)
	seq, err := conn.Send(wire.Frame{Kind: wire.KindQuery, Query: "thread_op", Session: session, Text: string(b)})
	if err != nil {
		return "", err
	}
	for {
		f, err := conn.Recv()
		if err != nil {
			return "", err
		}
		if f.Kind == wire.KindResult && f.ReplyTo == seq {
			if f.IsError {
				return f.Output, errors.New(f.Output)
			}
			return f.Output, nil
		}
	}
}

func watchThread(conn *client.Conn, session, threadID string, asJSON bool, stdout, stderr io.Writer) int {
	if _, err := conn.Send(wire.Frame{Kind: wire.KindAttach, Session: session, ThreadID: threadID}); err != nil {
		fmt.Fprintf(stderr, "karya thread watch: %v\n", err)
		return 1
	}
	for {
		f, err := conn.Recv()
		if err != nil {
			return 0
		}
		if asJSON {
			b, _ := json.Marshal(f)
			fmt.Fprintln(stdout, string(b))
		} else if f.Kind != wire.KindAttached {
			fmt.Fprintf(stdout, "[%s] %s %s\n", f.Kind, f.Status, f.Text)
		}
		if f.Kind == wire.KindThreadArchived || (f.Kind == wire.KindThreadStatus && (f.Status == "idle" || f.Status == "error" || f.Status == "incomplete")) {
			return 0
		}
	}
}

const usage = `karya thread <cmd> [flags]    drive persistent session threads against karyad
  list     [--session ID] [--active] [--json]
  spawn    [--session ID] [--name N] [--agent A] [--style fresh|fork] [--model M] [--harness H] [--foreground] [--json] "<prompt>"
  send     [--session ID] [--foreground] [--json] <thread|bg-N> "<message>"   idle: starts a turn; working: read before its next
           model call; waiting on a question: the answer
  read     [--session ID] [--tail N] [--json] <thread>
  watch    [--session ID] [--json] <thread>
  stop     [--session ID] [--json] <thread>
  archive  [--session ID] [--json] <thread>

<thread> is a thread's id or name. Without --session, list, spawn and names use the
session "default"; an id is found in any session of the folder.
`
