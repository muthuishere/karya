package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/lsp"
)

func TestInsideFolder(t *testing.T) {
	root := lsp.Canonical(t.TempDir())
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	outside := lsp.Canonical(t.TempDir())
	sibling := root + "-sibling"
	os.MkdirAll(sibling, 0o755)
	t.Cleanup(func() { os.RemoveAll(sibling) })
	cases := []struct {
		p    string
		want bool
	}{
		{"a.go", true},
		{"sub/b.go", true},
		{"./sub/../c.go", true},
		{"..dotfile.go", true}, // a name starting with "..", not a parent
		{filepath.Join(root, "d.go"), true},
		{root, true},
		{"../x.go", false},
		{"sub/../../x.go", false},
		{filepath.Join(outside, "e.go"), false},
		{filepath.Join(sibling, "f.go"), false}, // shares a name prefix with the root
		{"/", false},
	}
	for _, c := range cases {
		if got := inside(root, c.p); got != c.want {
			t.Errorf("inside(%q) = %v, want %v", c.p, got, c.want)
		}
	}
	// A symlink inside the folder that points out is outside.
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err == nil {
		if inside(root, "escape/secret.go") {
			t.Error("a symlink out of the folder was let through")
		}
	}
}

func TestLSPToolRefusesOutsidePathsBeforeAnyServer(t *testing.T) {
	root := t.TempDir()
	m := lsp.NewManager(root, lsp.Config{Servers: []lsp.ServerConfig{{Name: "x", Missing: "not here", ExtensionToLanguage: map[string]string{".go": "go"}}}})
	defer m.Close()
	tool := lspTool(m)
	for _, p := range []string{"../etc/passwd.go", "/etc/hosts.go"} {
		res, _ := tool.Execute(map[string]any{"operation": "hover", "file_path": p, "line": 1.0, "character": 1.0}, nil)
		if !res.IsError || !strings.Contains(res.Output, "outside the folder") {
			t.Errorf("%s: %+v", p, res)
		}
	}
	res, _ := tool.Execute(map[string]any{"operation": "hover", "file_path": "in.go", "line": "1", "character": 1}, nil)
	if !res.IsError || strings.Contains(res.Output, "outside") {
		t.Fatalf("in-folder path should reach the manager: %+v", res)
	}
}

func TestIntArg(t *testing.T) {
	for _, c := range []struct {
		v    any
		want int
	}{{3.9, 3}, {7, 7}, {" 12 ", 12}, {"x", 0}, {nil, 0}, {true, 0}} {
		if got := intArg(map[string]any{"k": c.v}, "k"); got != c.want {
			t.Errorf("intArg(%v) = %d", c.v, got)
		}
	}
}

func TestLSPDiagWaitEnv(t *testing.T) {
	for v, want := range map[string]int64{"": 1500, "0": 0, "250": 250, "-5": 1500, "abc": 1500} {
		t.Setenv("KARYA_LSP_DIAG_WAIT_MS", v)
		if got := lspDiagWait().Milliseconds(); got != want {
			t.Errorf("%q: %d", v, got)
		}
	}
}

func TestEditedPathsEdgeCases(t *testing.T) {
	root := filepath.FromSlash("/r")
	ev := tn.AfterToolEvent{Result: tn.ToolResult{Metadata: map[string]any{"files": []any{
		map[string]any{"path": "a/b.go", "status": "modified"},
		map[string]any{"path": "gone.go", "status": "deleted"},
		map[string]any{"path": ""},
		map[string]any{"status": "added"},
		"not a map",
		map[string]any{"path": filepath.FromSlash("/abs/c.go")},
	}}}}
	got := editedPaths(root, ev)
	want := []string{filepath.Join(root, "a", "b.go"), filepath.FromSlash("/abs/c.go")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
	if editedPaths(root, tn.AfterToolEvent{}) != nil {
		t.Fatal("no metadata")
	}
	if editedPaths(root, tn.AfterToolEvent{Result: tn.ToolResult{Metadata: map[string]any{"files": "x"}}}) != nil {
		t.Fatal("wrong type")
	}
}

func TestLSPAfterToolOff(t *testing.T) {
	e := &Toolnexus{}
	if e.lspAfterTool(nil, "s", tn.AfterToolEvent{}) != "" {
		t.Fatal("no manager, no output")
	}
}

func TestNewLSPOff(t *testing.T) {
	t.Setenv("KARYA_LSP", "off")
	if newLSP(t.TempDir()) != nil {
		t.Fatal("KARYA_LSP=off")
	}
}
