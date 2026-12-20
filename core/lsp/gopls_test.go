package lsp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGoplsEndToEnd runs the real gopls when it is installed (PATH or
// ~/go/bin); it is skipped otherwise. The server is shut down (process
// group killed) at the end.
func TestGoplsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	g := goplsConfig()
	if g.Missing != "" {
		t.Skip(g.Missing)
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/m\n\ngo 1.21\n")
	main := filepath.Join(root, "main.go")
	writeFile(t, main, `package main

import "fmt"

// Add returns a plus b.
func Add(a, b int) int { return a + b }

func main() {
	fmt.Println(Add(1, 2))
}
`)
	m := NewManager(root, Config{Servers: []ServerConfig{g}})
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// gopls may answer empty while it loads the workspace: poll.
	poll := func(q Query, ok func(Result) bool) Result {
		t.Helper()
		var r Result
		var err error
		for ctx.Err() == nil {
			r, err = m.Do(ctx, q)
			if err == nil && ok(r) {
				return r
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("%s: %+v %v", q.Operation, r, err)
		return r
	}
	// line 9: "\tfmt.Println(Add(1, 2))" — Add starts at character 14 (1-based, tab counts 1)
	r := poll(Query{Operation: "go_to_definition", FilePath: "main.go", Line: 9, Character: 14},
		func(r Result) bool { return strings.Contains(r.Result, "main.go:6:6") })
	r = poll(Query{Operation: "find_references", FilePath: "main.go", Line: 6, Character: 6},
		func(r Result) bool { return r.ResultCount == 2 })
	r = poll(Query{Operation: "hover", FilePath: "main.go", Line: 6, Character: 6},
		func(r Result) bool { return strings.Contains(r.Result, "func Add(a int, b int) int") })
	r = poll(Query{Operation: "document_symbol", FilePath: "main.go"},
		func(r Result) bool {
			return strings.Contains(r.Result, "Add (Function)") && strings.Contains(r.Result, "main (Function)")
		})
	r = poll(Query{Operation: "workspace_symbol", Query: "Add"},
		func(r Result) bool { return strings.Contains(r.Result, "Add (Function) main.go:6") })
	r = poll(Query{Operation: "incoming_calls", FilePath: "main.go", Line: 6, Character: 6},
		func(r Result) bool { return strings.Contains(r.Result, "main (Function)") })
	_ = r

	// An edit that breaks the build -> fresh diagnostics for the session.
	writeFile(t, main, strings.Replace(mustRead(t, main), "Add(1, 2)", "Add(1, \"x\")", 1))
	if !m.Edited(ctx, "s", main) {
		t.Fatal("gopls should be running")
	}
	// One edit only: later publishes (gopls type-checks after parsing) must
	// still reach the session.
	var got []FileDiagnostics
	for ctx.Err() == nil && len(got) == 0 {
		got = m.Drain("s")
		time.Sleep(50 * time.Millisecond)
	}
	text := FormatDiagnostics(m.Root(), got, 0)
	if !strings.Contains(text, "main.go:") || !strings.Contains(text, "9:") || !strings.Contains(text, "Error") {
		t.Fatalf("diagnostics: %s", text)
	}

	// Fix it, then a comment-only change of a clean file: Wait must not sit
	// out its whole timeout (gopls republishes on save even when nothing
	// changed).
	writeFile(t, main, strings.Replace(mustRead(t, main), "Add(1, \"x\")", "Add(1, 2)", 1))
	m.Edited(ctx, "s", main)
	m.Wait(ctx, "s", []string{main}, 10*time.Second)
	writeFile(t, main, mustRead(t, main)+"// comment\n")
	start := time.Now()
	m.Edited(ctx, "s", main)
	m.Wait(ctx, "s", []string{main}, 10*time.Second)
	t.Logf("clean comment-only edit: diagnostics wait %v", time.Since(start))
	if d := m.Drain("s"); len(d) != 0 {
		t.Fatalf("clean file still reports %v", d)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
