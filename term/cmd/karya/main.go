// Command karya is the one binary:
//
//	karya                 terminal UI (starts the folder's server if none runs)
//	karya -p "prompt"     one prompt, printed (--output-format text|json|stream-json)
//	karya connect [id]    add or check a provider key
//	karya ctl <cmd>       drive a running terminal UI (scripts, other agents)
//	karya acp             Agent Client Protocol on stdio, for editors (Zed, ...)
//	karya code check|ops  check a Code Mode script, list its ops
//	karya doctor          check the setup: disk access, server, keys, MCP
//	karya serve           the per-folder server; clients start it, users never need to
//
// The server is always its own detached process, so a crashed or closed
// client never takes a running turn with it.
package main

import (
	"fmt"
	"os"

	"github.com/muthuishere/karya/core/cli/acp"
	"github.com/muthuishere/karya/core/cli/code"
	"github.com/muthuishere/karya/core/cli/connect"
	"github.com/muthuishere/karya/core/cli/doctor"
	"github.com/muthuishere/karya/core/cli/initcmd"
	"github.com/muthuishere/karya/core/cli/mcp"
	"github.com/muthuishere/karya/core/cli/memsettings"
	"github.com/muthuishere/karya/core/cli/prompt"
	"github.com/muthuishere/karya/core/cli/providers"
	"github.com/muthuishere/karya/core/cli/serve"
	"github.com/muthuishere/karya/core/cli/thread"
	usagecli "github.com/muthuishere/karya/core/cli/usage"
	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/term/internal/ctl"
	"github.com/muthuishere/karya/term/internal/tui"
	"github.com/muthuishere/karya/term/internal/ui"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if exe, err := os.Executable(); err == nil {
		client.ServeCommand = []string{exe, "serve"}
		ui.ConnectBin = func() string { return exe }
		ui.ConnectArgs = []string{"connect"}
		tui.ResumeArgv = []string{exe, "--resume"}
	}
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			server.Version = tui.BuildVersion()
			return serve.Main(args[1:])
		case "acp":
			return acp.Main(args[1:])
		case "connect":
			return connect.Main(args[1:])
		case "code":
			return code.Main(args[1:])
		case "thread":
			return thread.Main(args[1:])
		case "mcp":
			return mcp.Main(args[1:])
		case "init": // karya init: reuse what other agents have set up
			return initcmd.Main(args[1:])
		case "ctl":
			return ctl.Main(args[1:])
		case "doctor":
			return doctor.Main(args[1:], doctor.Host{Version: tui.BuildVersion(), Sockets: ctl.CheckDir})
		case "providers":
			return providers.Main(args[1:])
		case "usage": // karya usage clean [--apply]: take test rows out of the usage ledger
			return usagecli.Main(args[1:])
		case "edit-memory-settings": // hidden: for IDE hosts, not in usage
			return memsettings.Main(args[1:])
		case "ask": // same as -p: karya ask [--json] "prompt"
			return prompt.Main(args[1:])
		case "rewind": // karya rewind [N] [--resume ID]: go back N prompts, no terminal needed
			return prompt.RewindMain(args[1:])
		case "export": // karya export [path] [--session ID]: write a session as Markdown
			return prompt.ExportMain(args[1:])
		case "continue", "resume":
			return tui.Command(args[0], args[1:])
		case "version", "--version":
			fmt.Println("karya", tui.BuildVersion())
			return 0
		case "help", "-h", "--help":
			fmt.Print(usage)
			return 0
		}
	}
	if rest, ok := printMode(args); ok {
		return prompt.Main(rest)
	}
	return tui.Main(args)
}

// printMode reports whether -p/--print is present and returns args without it.
func printMode(args []string) ([]string, bool) {
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == "-p" || a == "--print" {
			return append(append([]string{}, args[:i]...), args[i+1:]...), true
		}
	}
	return args, false
}

const usage = `karya                 terminal UI for this folder
                      (-n/--name NAME, --file FILE_ID:PATH, -c, --resume ID, --resume-global, --bypass)
karya continue ["prompt"]
                      the same as karya -c: this folder's newest session with its last messages;
                      a prompt is sent to it. With no earlier session, a new one starts
karya resume [ID]     the same as --resume ID; without an ID, pick a session
karya ask "prompt"    same as -p; --json prints one JSON object (.final_output is the answer)
karya --worktree [name]
                      the same, in a new git worktree next to the repo
                      (<repo>-wt-<name>, branch <name>; "#12" or a PR URL → pr-12);
                      removed on exit if unchanged. Add --tmux for a tmux
                      session with dev-server panes when package.json has them
karya -p "prompt"     run one prompt and print the answer
                      (--output-format text|json|stream-json, --harness standard|freehand|codemode, -c, --resume ID, --bypass,
                      --trust-project-mcp: start this folder's untrusted MCP servers without recording trust)
karya rewind [N]      go back N prompts (default 1) in the newest session, or --resume ID,
                      without a terminal; --json for scripts (files the edit tools changed are put back; bash changes are not)
karya export [path]   write the newest session (or --session ID) as Markdown;
                      default karya-session-<short id>.md in the folder
karya init            show what Karya already uses from other agents (rules, skills, MCP servers,
                      agent CLIs, key names, local models) and import the rest (Codex MCP servers,
                      Claude Code and opencode agents and commands, unread skills) into
                      ~/.karya/extensions/imported; asks first (--yes, --dry-run, --json)
karya connect [id]    add or check a provider key
karya providers test <id[/model]> [--json]
                      check a provider: list models, send one tiny request (exit 0 ok, 1 failed)
karya doctor [--json] check the setup: macOS Full Disk Access (UI and server), server version, keys,
                      MCP servers, bash, sockets; --open-settings opens the permission page
                      (exit 0 ok, 1 a check failed)
karya usage clean [--apply]
                      find (and remove) rows Karya's own tests left in ~/.karya/usage
karya acp             Agent Client Protocol on stdio (point your editor at "karya acp")
karya code check <file|->  check a Code Mode script without running it (exit 0/1/2)
karya code ops [--json]    the ops a Code Mode script can call
karya thread <cmd>    drive persistent session threads (list, spawn, send, read, watch, stop, archive)
karya mcp             serve Karya thread orchestration tools over MCP stdio (JSON-RPC 2.0)
karya ctl <cmd>       drive a running terminal UI from a script or another agent
                      (list, status, type, send, key, menu, select, approve, deny,
                      read, wait, session, commands, queue; "karya ctl help").
                      Owner-only unix socket in ~/.karya/run, no TCP;
                      KARYA_CTL=off starts the UI without it
karya serve           run the folder's server in the foreground (normally started for you)
karya --version       print the version
`
