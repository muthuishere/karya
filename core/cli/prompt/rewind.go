package prompt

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
	"github.com/muthuishere/karya/core/wire"
)

const rewindUsage = "usage: karya rewind [N] [--resume <id> | --continue] [--dir <path>] [--no-spawn] [--json]\n" +
	"  go back N prompts (default 1) in a session, like /rewind in the terminal.\n" +
	"  The session is --resume <id>, or the newest one (--continue, the default).\n" +
	"  Files changed by edit, write, apply_patch and notebook_edit in the dropped prompts are put back; bash changes are not."

type rewindOptions struct {
	n       int
	resume  string
	cont    bool
	dir     string
	noSpawn bool
	json    bool
}

func parseRewindArgs(args []string) (rewindOptions, error) {
	o := rewindOptions{n: 1}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--continue" || a == "-c":
			o.cont = true
		case a == "--json":
			o.json = true
		case a == "--no-spawn":
			o.noSpawn = true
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
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			return o, fmt.Errorf("unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	if o.cont && o.resume != "" {
		return o, errors.New("--continue and --resume are exclusive")
	}
	if len(pos) > 1 {
		return o, errors.New("too many arguments: expected one number")
	}
	if len(pos) == 1 {
		n, err := strconv.Atoi(pos[0])
		if err != nil || n < 1 {
			return o, fmt.Errorf("%q: N must be a whole number, 1 or more", pos[0])
		}
		o.n = n
	}
	return o, nil
}

// RewindMain is `karya rewind`.
func RewindMain(args []string) int {
	return runRewind(context.Background(), args, os.Stdout, os.Stderr, client.ExecSpawn)
}

type rewindJSON struct {
	Session string `json:"session"`
	OK      bool   `json:"ok"`
	Prompt  string `json:"prompt,omitempty"`
	Output  string `json:"output,omitempty"`
	Error   string `json:"error,omitempty"`
}

// runRewind is RewindMain without process globals, so tests drive it in-process.
func runRewind(ctx context.Context, args []string, stdout, stderr io.Writer, spawn client.SpawnFunc) int {
	o, err := parseRewindArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "karya rewind: %v\n%s\n", err, rewindUsage)
		return exitUsage
	}
	if o.dir == "" {
		if o.dir, err = os.Getwd(); err != nil {
			fmt.Fprintf(stderr, "karya rewind: %v\n", err)
			return exitErr
		}
	}
	if o.noSpawn {
		spawn = nil
	}
	conn, err := client.Ensure(ctx, o.dir, spawn, client.StartWait)
	if err != nil {
		fmt.Fprintf(stderr, "karya rewind: %v\n", err)
		return exitErr
	}
	defer conn.Close()

	fail := func(session string, err error) int {
		if o.json {
			b, _ := json.Marshal(rewindJSON{Session: session, Error: err.Error()})
			fmt.Fprintln(stdout, string(b))
		} else {
			fmt.Fprintf(stderr, "karya rewind: %v\n", err)
		}
		return exitErr
	}

	session := o.resume
	if session == "" { // --continue, the default: the newest session
		out, err := askServer(conn, "sessions", "", "")
		if err != nil {
			return fail("", err)
		}
		first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
		first = strings.TrimSpace(strings.TrimSuffix(first, "(current)"))
		if first == "" || first == "no sessions" {
			return fail("", errors.New("no sessions in this folder to rewind"))
		}
		session = first
	}
	out, err := askServer(conn, "rewind", session, strconv.Itoa(o.n))
	if err != nil {
		return fail(session, err)
	}
	if o.json {
		_, prompt, _ := strings.Cut(out, "\n\nprompt: ")
		b, _ := json.Marshal(rewindJSON{Session: session, OK: true, Prompt: prompt, Output: out})
		fmt.Fprintln(stdout, string(b))
		return exitOK
	}
	fmt.Fprintln(stdout, out)
	return exitOK
}

// askServer sends one query and waits for its result frame. An error result
// comes back as an error carrying the server's text.
func askServer(conn *client.Conn, query, session, arg string) (string, error) {
	seq, err := conn.Send(wire.Frame{Kind: wire.KindQuery, Query: query, Text: arg, Session: session})
	if err != nil {
		return "", err
	}
	timer := time.AfterFunc(30*time.Second, func() { conn.Close() }) // a stuck server must not hang a script
	defer timer.Stop()
	for {
		f, err := conn.Recv()
		if err != nil {
			if wire.Recoverable(err) {
				continue
			}
			return "", fmt.Errorf("lost the connection to the karya server: %w", err)
		}
		if f.Kind != wire.KindResult || f.ReplyTo != seq {
			continue
		}
		if f.IsError {
			return "", errors.New(f.Output)
		}
		return f.Output, nil
	}
}
