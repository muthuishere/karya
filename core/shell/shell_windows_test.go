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
		"type \"" + filepath.Join(dir, "a b.txt") + "\"":     "found me",
		"cd /d \"" + dir + "\" && type \"a b.txt\"":          "found me",
		"echo 100% \"a & b\" 5%":                             "100% \"a & b\" 5%",
		"echo \"a & b\"":                                     "\"a & b\"",
		"powershell -NoProfile -Command \"'x' + 'y z'\"":     "xy z",
		"\"%SystemRoot%\\System32\\cmd.exe\" /c echo \"hi\"": "hi",
	} {
		out, err := Command(context.Background(), line).CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("%s\n got %v %q\nwant %q", line, err, out, want)
		}
	}
}

// Text in a command that names the variable Escape uses for a quote stays
// text: it must not end the quotes around it and run what follows.
func TestQuotedTextStaysQuoted(t *testing.T) {
	run := func(name string) {
		t.Helper()
		line := "echo \"%" + name + "% & echo LIVE & echo %" + name + "%\""
		out, err := Command(context.Background(), line).CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != strings.TrimPrefix(line, "echo ") {
			t.Errorf("%s\n got %v %q", line, err, got)
		}
	}
	run("KARYA_Q")
	used := func() (names []string) {
		Escape("\"")
		for _, kv := range os.Environ() {
			if n, v, _ := strings.Cut(kv, "="); v == "\"" {
				names = append(names, n)
			}
		}
		return names
	}
	names := used()
	if len(names) != 1 {
		t.Fatalf("variables that hold a quote: %v", names)
	}
	run(names[0])
	run(strings.ToLower(used()[0]))
	if again := used(); len(again) != 1 || again[0] == names[0] {
		t.Errorf("variables that hold a quote: %v after %v", again, names)
	}
}
