package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Double quotes in a command line reach cmd.exe as they were written.
func TestQuotes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my project (v2)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a b.txt"), []byte("found me\r\n"), 0o644)
	for line, want := range map[string]string{
		"type \"" + filepath.Join(dir, "a b.txt") + "\"": "found me",
		"cd /d \"" + dir + "\" && type \"a b.txt\"":      "found me",
		"echo \"a & b\"": "\"a & b\"",
		"powershell -NoProfile -Command \"'x' + 'y z'\"":     "xy z",
		"\"%SystemRoot%\\System32\\cmd.exe\" /c echo \"hi\"": "hi",
	} {
		out, err := Command(context.Background(), line).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("%s\n got %v %q\nwant %q", line, err, out, want)
		}
	}
}
