// Package memsettings is the hidden `karya edit-memory-settings --json`
// command: an IDE host pipes one JSON settings edit on stdin, the command
// writes it and prints {"ok":true,"written":"<path>"}. It is not for typing
// by hand, so a terminal on stdin is refused.
//
// The edit (memory.Edit): {"target":"machine"|"folder", "folder":"/abs",
// "autoMemory":bool, "readOnly":bool, "dream":"off|manual|idle",
// "dreamIdleMinutes":n, "dreamMinWrites":n, "dreamModel":"provider/model"}.
// Unknown keys are refused.
package memsettings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/muthuishere/karya/core/memory"
)

// maxEdit is the most stdin that is read; a longer edit is refused.
const maxEdit = 4096

// Main runs the command on the process's stdin and stdout.
func Main(args []string) int {
	home, _ := os.UserHomeDir()
	return Run(args, os.Stdin, isTTY(os.Stdin), os.Stdout, home)
}

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// Run is Main with its inputs given.
func Run(args []string, in io.Reader, tty bool, out io.Writer, home string) int {
	reply := func(v map[string]any) {
		b, _ := json.Marshal(v)
		fmt.Fprintln(out, string(b))
	}
	fail := func(err error) int {
		reply(map[string]any{"ok": false, "error": err.Error()})
		return 1
	}
	if len(args) != 1 || args[0] != "--json" {
		return fail(errors.New("usage: karya edit-memory-settings --json < edit.json"))
	}
	if tty {
		return fail(errors.New("stdin is a terminal; pipe one JSON edit in"))
	}
	raw, err := io.ReadAll(io.LimitReader(in, maxEdit+1))
	if err != nil {
		return fail(err)
	}
	if len(raw) > maxEdit {
		return fail(fmt.Errorf("edit is over %d bytes", maxEdit))
	}
	e, err := memory.ParseEdit(raw)
	if err != nil {
		return fail(err)
	}
	p, err := e.Apply(home)
	if err != nil {
		return fail(err)
	}
	reply(map[string]any{"ok": true, "written": p})
	return 0
}
