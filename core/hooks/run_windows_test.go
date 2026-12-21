package hooks

import (
	"context"
	"testing"
	"time"
)

// A hook on Windows runs in PowerShell; the exit code of its program is the
// hook's, so 2 blocks there too.
func TestHookExitCodesOnWindows(t *testing.T) {
	d := &Dispatcher{Root: t.TempDir()}
	for _, c := range []struct {
		command string
		code    int
	}{
		{"cmd /c exit 2", 2},
		{"cmd /c exit 3", 3},
		{"cmd /c exit 0", 0},
		{"exit 2", 2},
		{"cmd /c exit 2; Write-Output later", 0}, // the last command counts, as in sh
		{"Get-Item no-such-file-here", 1},
		{"cmd /c exit 2; Get-Item no-such-file-here", 2}, // cannot be told from a program that failed last: it blocks
		{"cmd /c exit 2; Get-Item no-such-file-here; exit 1", 1},
		{"Write-Output \"two words\" # a comment", 0},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		o := d.runCommand(ctx, &Hook{Command: c.command}, &Config{}, []byte("{}"))
		cancel()
		if o.code != c.code {
			t.Errorf("%s: exit %d, want %d (%v %s)", c.command, o.code, c.code, o.err, o.stderr)
		}
	}
}
