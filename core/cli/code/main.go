// Package code is `karya code`: check a Code Mode script, or list the ops a
// script can call, without a running server.
//
//	karya code check <file|-> [--json]   exit 0 ok, 1 diagnostics, 2 usage
//	karya code ops [--json]
package code

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	cm "github.com/muthuishere/clicodemode/codemode"

	"github.com/muthuishere/karya/core/codemode"
	"github.com/muthuishere/karya/core/server"
)

// Exit codes.
const (
	ExitOK          = 0
	ExitDiagnostics = 1
	ExitUsage       = 2
)

const usage = `karya code check <file|-> [--json]   check a Code Mode script; nothing runs
                                    (exit 0 ok, 1 problems found, 2 usage)
karya code ops [--json]             the ops a script can call (MCP servers' ops
                                    exist only inside a running session)
`

// Main runs `karya code` with the arguments after "code".
func Main(args []string) int { return run(args, os.Stdin, os.Stdout, os.Stderr) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	asJSON := false
	var rest []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	root, _ := os.Getwd()
	reg := server.CodeModeOps(root)
	switch rest[0] {
	case "check":
		if len(rest) != 2 {
			fmt.Fprint(stderr, usage)
			return ExitUsage
		}
		name := rest[1]
		var src []byte
		var err error
		if name == "-" {
			name = "<stdin>"
			src, err = io.ReadAll(stdin)
		} else {
			src, err = os.ReadFile(name)
		}
		if err != nil {
			fmt.Fprintf(stderr, "karya code check: %v\n", err)
			return ExitUsage
		}
		diags := Check(reg, string(src))
		if asJSON {
			b, _ := json.MarshalIndent(map[string]any{"ok": len(diags) == 0, "diagnostics": diags}, "", "  ")
			fmt.Fprintln(stdout, string(b))
		} else {
			for _, d := range diags {
				fmt.Fprintf(stdout, "%s:%s: %s\n", name, d.String(), d.Kind)
				if d.Snippet != "" {
					fmt.Fprintln(stdout, d.Snippet)
				}
			}
			if len(diags) == 0 {
				fmt.Fprintf(stdout, "%s: ok\n", name)
			}
		}
		if len(diags) > 0 {
			return ExitDiagnostics
		}
		return ExitOK
	case "ops":
		if len(rest) != 1 {
			fmt.Fprint(stderr, usage)
			return ExitUsage
		}
		ops := reg.Operations()
		if asJSON {
			b, _ := json.MarshalIndent(ops, "", "  ")
			fmt.Fprintln(stdout, string(b))
			return ExitOK
		}
		for _, op := range ops {
			d, _, _ := strings.Cut(op.Description, "\n")
			if len(d) > 100 {
				d = d[:100] + "…"
			}
			fmt.Fprintf(stdout, "%-28s %s\n", op.Name, d)
		}
		fmt.Fprintln(stdout, "mcp.<server>.<tool>          tools of connected MCP servers (inside a session)")
		return ExitOK
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return ExitOK
	}
	fmt.Fprintf(stderr, "karya code: unknown command %q\n%s", rest[0], usage)
	return ExitUsage
}

// Check is the same check a REPL call runs before a script: syntax, ops and
// literal arguments, and the engine's own rules (no external programs).
// Calls to mcp.* are not reported as unknown: servers connect at run time.
func Check(reg *cm.Registry, src string) []codemode.Diagnostic {
	_, diags := codemode.Analyze(cm.NewEngine(reg), src, func(op string) bool { return strings.HasPrefix(op, "mcp.") })
	return diags
}
