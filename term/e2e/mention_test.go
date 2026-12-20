//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Typing @ma in a folder with main.go offers it; enter inserts the path.
func TestMentionMenuInsertsFile(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "mentionrun")
	os.WriteFile(filepath.Join(r.dir, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(r.dir, "notes.txt"), []byte("x\n"), 0o644)

	r.must("type", "open @ma")
	m := r.menu()
	if m.Kind != "mention" || len(m.Items) != 1 || m.Items[0] != "@main.go" {
		t.Fatalf("menu %+v\n%s", m, r.screen())
	}
	if s := r.screen(); !strings.Contains(s, "@main.go") {
		t.Fatalf("the dropdown is not on screen:\n%s", s)
	}
	r.must("key", "enter")
	if s := r.state(); s.Input != "open @main.go " {
		t.Fatalf("input %q", s.Input)
	}
	if m := r.menu(); m.Kind != "none" {
		t.Fatalf("menu still open: %+v", m)
	}
}
