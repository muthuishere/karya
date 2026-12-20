package prompt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/client"
)

const exportUsage = "usage: karya export [path] [--session <id>] [--dir <path>] [--no-spawn]\n" +
	"  write a session as Markdown, like /export in the terminal.\n" +
	"  The session is --session <id>, or the newest one. path is relative to the\n" +
	"  folder; the default is karya-session-<short id>.md."

// ExportMain is `karya export`.
func ExportMain(args []string) int {
	return runExport(context.Background(), args, os.Stdout, os.Stderr, client.ExecSpawn)
}

// runExport is ExportMain without process globals, so tests drive it in-process.
func runExport(ctx context.Context, args []string, stdout, stderr io.Writer, spawn client.SpawnFunc) int {
	var session, dir, path string
	usage := func(err error) int {
		fmt.Fprintf(stderr, "karya export: %v\n%s\n", err, exportUsage)
		return exitUsage
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-spawn":
			spawn = nil
		case a == "--session" || a == "--resume" || a == "-r" || a == "--dir":
			if i+1 >= len(args) {
				return usage(fmt.Errorf("%s needs a value", a))
			}
			i++
			if a == "--dir" {
				dir = args[i]
			} else {
				session = args[i]
			}
		case strings.HasPrefix(a, "--session="):
			session = strings.TrimPrefix(a, "--session=")
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		case strings.HasPrefix(a, "-") && a != "-":
			return usage(fmt.Errorf("unknown flag %s", a))
		case path != "":
			return usage(errors.New("too many arguments: expected one path"))
		default:
			path = a
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "karya export: %v\n", err)
		return exitErr
	}
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return fail(err)
		}
	}
	conn, err := client.Ensure(ctx, dir, spawn, 5*time.Second)
	if err != nil {
		return fail(err)
	}
	defer conn.Close()
	if session == "" { // the newest session
		out, err := askServer(conn, "sessions", "", "")
		if err != nil {
			return fail(err)
		}
		first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
		first = strings.TrimSpace(strings.TrimSuffix(first, "(current)"))
		if first == "" || first == "no sessions" {
			return fail(errors.New("no sessions in this folder to export"))
		}
		session = first
	}
	out, err := askServer(conn, "export", session, path)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, out)
	return exitOK
}
