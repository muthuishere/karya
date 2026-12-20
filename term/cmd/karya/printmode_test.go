package main

import (
	"strings"
	"testing"
)

// -p / --print anywhere before "--" picks print mode; only that one argument
// is removed, and prompt text that itself says "-p" is kept.
func TestPrintModeCombos(t *testing.T) {
	for _, c := range []struct {
		in   []string
		ok   bool
		rest string
	}{
		{[]string{"-p", "explain -p flags"}, true, "explain -p flags"},
		{[]string{"--print", "-c", "hi"}, true, "-c hi"},
		{[]string{"-c", "--resume", "id", "-p", "x"}, true, "-c --resume id x"},
		{[]string{"-n", "name", "--bypass"}, false, "-n name --bypass"},
		{[]string{"-p", "a", "-p", "b"}, true, "a -p b"},
		{[]string{"--prompt", "x"}, false, "--prompt x"},
		{nil, false, ""},
	} {
		rest, ok := printMode(c.in)
		if ok != c.ok || strings.Join(rest, " ") != c.rest {
			t.Errorf("%v -> %v %v, want %q %v", c.in, rest, ok, c.rest, c.ok)
		}
	}
	// The caller's slice is not modified.
	in := []string{"-p", "a", "b"}
	printMode(in)
	if strings.Join(in, " ") != "-p a b" {
		t.Fatalf("input changed: %v", in)
	}
}

// help / -h / --help print the usage, which names every terminal flag.
func TestUsageListsFlags(t *testing.T) {
	for _, f := range []string{"karya rewind", "-n/--name", "--file", "-c", "--resume", "--bypass", "--worktree", "--tmux", "-p"} {
		if !strings.Contains(usage, f) {
			t.Errorf("usage lacks %s", f)
		}
	}
}
