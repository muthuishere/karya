package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Double quotes in a command reach cmd.exe as they were written.
func TestBashQuotesOnWindows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "my project (v2)")
	if err := os.MkdirAll(filepath.Join(root, "src files"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "src files", "a b.txt"), []byte("found me\r\n"), 0o644)
	for _, c := range []struct{ command, want string }{
		{"type \"src files\\a b.txt\"", "found me"},
		{"cd \"" + root + "\\src files\" && type \"a b.txt\"", "found me"},
		{"\"%SystemRoot%\\System32\\findstr.exe\" /c:\"found me\" \"src files\\a b.txt\"", "found me"},
		{"echo \"a & b\"", "\"a & b\""},
		{"echo plain", "plain"},
		{"powershell -NoProfile -Command \"Write-Output ('x' + 'y z')\"", "xy z"},
		{"echo x> \"src files\\out put.txt\" && type \"src files\\out put.txt\"", "x"},
	} {
		res, err := builtin(t, root, "bash").Execute(map[string]any{"command": c.command}, nil)
		if err != nil || res.IsError || !strings.Contains(res.Output, c.want) {
			t.Errorf("%s\n got %v %q\nwant %q", c.command, err, res.Output, c.want)
		}
	}
}
