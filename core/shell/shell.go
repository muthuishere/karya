// Package shell runs one command line in the machine's shell: sh, or cmd.exe
// on Windows (the shell Karya's bash tool uses there too).
package shell

import (
	"context"
	"os/exec"
)

// Command is line in the shell.
func Command(ctx context.Context, line string) *exec.Cmd {
	argv := append(argv(), Escape(line))
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}
