package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/muthuishere/karya/core/lsp/lsptest"
	"github.com/muthuishere/karya/core/testhome"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain doubles as a fake language server: run with KARYA_FAKE_LSP=1 it
// speaks enough LSP over stdio to exercise the client end to end.
func TestMain(m *testing.M) {
	if os.Getenv("KARYA_FAKE_LSP") == "1" {
		lsptest.Serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
	done := testhome.Isolate()
	rc := m.Run()
	done()
	os.Exit(rc)
}

func fakeConfig(t *testing.T, env map[string]string) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := map[string]string{"KARYA_FAKE_LSP": "1"}
	for k, v := range env {
		e[k] = v
	}
	two := 2
	return Config{Servers: []ServerConfig{{Name: "fake", Command: exe, Env: e,
		ExtensionToLanguage: map[string]string{".fk": "fake"}, MaxRestarts: &two, RequestTimeout: 5000,
		Settings: map[string]any{"fake": map[string]any{"opt": "on"}}}}}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFramingRoundTrip(t *testing.T) {
	cr, sw := io.Pipe() // server -> client
	sr, cw := io.Pipe() // client -> server
	go func() { lsptest.Serve(sr, sw); sw.Close() }()
	var got atomic.Int32
	c := NewConn(cr, cw, Handlers{
		OnNotify:  func(m string, _ json.RawMessage) { got.Add(1) },
		OnRequest: func(m string, _ json.RawMessage) (any, *RPCError) { return []any{"x"}, nil },
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var init map[string]any
	if err := c.Call(ctx, "initialize", map[string]any{}, &init); err != nil {
		t.Fatal(err)
	}
	if _, ok := init["capabilities"]; !ok {
		t.Fatalf("initialize result: %v", init)
	}
	if err := c.Call(ctx, "textDocument/hover", map[string]any{"position": Position{Character: 3}}, nil); err != nil {
		t.Fatal(err)
	}
	cw.Close()
	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("conn did not end when the stream closed")
	}
	if err := c.Call(ctx, "x", nil, nil); err != ErrClosed {
		t.Fatalf("call after close: %v", err)
	}
}

func TestReadMessageBadLength(t *testing.T) {
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: x\r\n\r\n"))); err == nil {
		t.Fatal("want error")
	}
	body, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Type: a\r\nContent-Length: 2\r\n\r\n{}")))
	if err != nil || string(body) != "{}" {
		t.Fatalf("%q %v", body, err)
	}
}

func TestToolOperationsAgainstFakeServer(t *testing.T) {
	root := t.TempDir()
	exec.Command("git", "-C", root, "init", "-q").Run()
	writeFile(t, filepath.Join(root, ".gitignore"), "ignored/\n")
	writeFile(t, filepath.Join(root, "a.fk"), "héllo world\nsecond line\n")
	writeFile(t, filepath.Join(root, "ignored", "x.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, map[string]string{"FAKE_LSP_CM": "2"}))
	m.SetBackoff(time.Millisecond)
	defer m.Close()
	ctx := context.Background()

	r, err := m.Do(ctx, Query{Operation: "go_to_definition", FilePath: "a.fk", Line: 1, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	// UTF-16 col 5 on "héllo" is rune col 5 -> shown 1-based as 6
	if r.ResultCount != 1 || !strings.Contains(r.Result, "a.fk:1:6") {
		t.Fatalf("definition: %+v", r)
	}
	// ContentModified twice, then answered; the git-ignored hit is filtered.
	r, err = m.Do(ctx, Query{Operation: "find_references", FilePath: "a.fk", Line: 1, Character: 1})
	if err != nil {
		t.Fatal(err)
	}
	if r.ResultCount != 1 || r.FileCount != 1 || !strings.Contains(r.Result, "a.fk:2:1: second line") || strings.Contains(r.Result, "ignored") {
		t.Fatalf("references: %+v", r)
	}
	// character 3 (1-based) after "hé" -> UTF-16 2; the answer echoes the
	// configuration the server asked us for.
	deadline := time.Now().Add(3 * time.Second)
	for {
		r, err = m.Do(ctx, Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 3})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Result, `cfg="on"`) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(r.Result, `cfg="on"`) || !strings.Contains(r.Result, "char=2") {
		t.Fatalf("hover: %+v", r)
	}
	r, err = m.Do(ctx, Query{Operation: "document_symbol", FilePath: "a.fk"})
	if err != nil || r.ResultCount != 2 || !strings.Contains(r.Result, "Outer (Struct)") || !strings.Contains(r.Result, "  inner (Method) line 3") {
		t.Fatalf("symbols: %+v %v", r, err)
	}
	if _, err := m.Do(ctx, Query{Operation: "hover", FilePath: "a.go", Line: 1, Character: 1}); err == nil || !strings.Contains(err.Error(), "no language server") {
		t.Fatalf("unhandled extension: %v", err)
	}
	if _, err := m.Do(ctx, Query{Operation: "nope", FilePath: "a.fk"}); err == nil {
		t.Fatal("unknown op accepted")
	}
}

func TestContentModifiedGivesUpAfterThreeRetries(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, map[string]string{"FAKE_LSP_CM": "4"}))
	m.SetBackoff(time.Millisecond)
	defer m.Close()
	_, err := m.Do(context.Background(), Query{Operation: "find_references", FilePath: "a.fk", Line: 1, Character: 1})
	var re *RPCError
	if err == nil || !strings.Contains(err.Error(), "content modified") {
		t.Fatalf("want ContentModified after 3 retries, got %v (%T %v)", err, err, re)
	}
}

func TestDiagnosticsAfterEditDropStaleAndDrainPerSession(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "a.fk")
	writeFile(t, f, "fine\n")
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	ctx := context.Background()

	// Cold: the server starts in the background; the edit does not wait.
	if m.Edited(ctx, "s1", f) {
		t.Fatal("cold server reported running")
	}
	m.Wait(ctx, "s1", []string{f}, 5*time.Second)
	if d := m.Drain("s1"); len(d) != 0 {
		t.Fatalf("clean file produced %v", d)
	}
	writeFile(t, f, "fine\n  BAD here\nBAD again\n")
	if !m.Edited(ctx, "s1", f) {
		t.Fatal("warm server reported cold")
	}
	m.Wait(ctx, "s1", []string{f}, 5*time.Second)
	d := m.Drain("s1")
	if len(d) != 1 || len(d[0].Diagnostics) != 2 || d[0].Diagnostics[0].Message != "found BAD" {
		t.Fatalf("diagnostics: %+v (stale set must be dropped)", d)
	}
	if got := FormatDiagnostics(m.Root(), d, 0); !strings.Contains(got, "a.fk:\n  2:3 Warning: found BAD [fake]") {
		t.Fatalf("format: %s", got)
	}
	if len(m.Drain("s1")) != 0 {
		t.Fatal("drain did not clear")
	}
	if len(m.Drain("s2")) != 0 {
		t.Fatal("another session got s1's diagnostics")
	}
}

func TestRestartCapThenFailed(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, map[string]string{"FAKE_LSP_CRASH": "1"})) // max_restarts 2
	defer m.Close()
	ctx := context.Background()
	q := Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 1}
	for i := 0; i < 3; i++ {
		if _, err := m.Do(ctx, q); err == nil {
			t.Fatalf("crash %d: no error", i)
		}
		waitState(t, m, "fake", StateRunning, true)
	}
	_, err := m.Do(ctx, q)
	if err == nil || !strings.Contains(err.Error(), "max_restarts 2") {
		t.Fatalf("after the cap: %v", err)
	}
	if m.Servers()["fake"] != StateError {
		t.Fatalf("state %v", m.Servers())
	}
}

// waitState waits until the server is (not, when negate) in st.
func waitState(t *testing.T, m *Manager, name string, st State, negate bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if (m.Servers()[name] == st) != negate {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s state %v", name, m.Servers()[name])
}

func TestStartFailureMessages(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, Config{Servers: []ServerConfig{{Name: "gone", Command: filepath.Join(root, "no-such-bin"),
		ExtensionToLanguage: map[string]string{".fk": "fake"}}}})
	defer m.Close()
	_, err := m.Do(context.Background(), Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 1})
	if err == nil || !strings.Contains(err.Error(), "ENOENT") {
		t.Fatalf("missing binary: %v", err)
	}
	m2 := NewManager(root, Config{Servers: []ServerConfig{{Name: "gopls", Missing: "gopls is not on PATH",
		ExtensionToLanguage: map[string]string{".fk": "go"}}}})
	_, err = m2.Do(context.Background(), Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 1})
	if err == nil || !strings.Contains(err.Error(), "server not available") {
		t.Fatalf("missing builtin: %v", err)
	}
}

func TestOpenDocsLRU(t *testing.T) {
	root := t.TempDir()
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	s := m.servers[0]
	ctx := context.Background()
	for i := 0; i < maxOpenDocs+5; i++ {
		p := filepath.Join(m.Root(), "f"+string(rune('a'+i%26))+string(rune('a'+i/26))+".fk")
		writeFile(t, p, "x\n")
		if err := s.Sync(ctx, p, "fake", false, nil); err != nil {
			t.Fatal(err)
		}
	}
	s.dmu.Lock()
	n := len(s.docs)
	s.dmu.Unlock()
	if n != maxOpenDocs {
		t.Fatalf("open docs %d, want %d", n, maxOpenDocs)
	}
}

func TestLoadConfig(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	lookPath = func(name string) (string, error) {
		if name == "gopls" || name == "tsls" {
			return "/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
	defer func() { lookPath = exec.LookPath }()
	writeFile(t, MachinePath(home), `{"lsp": {
		"ts": {"command": "tsls", "args": ["--stdio", "--root=${root}"], "extension_to_language": {".ts": "typescript", ".go": "go"}},
		"bad1": {"extension_to_language": {".x": "x"}},
		"bad2": {"command": "y", "extension_to_language": {}},
		"z": {"command": "missing-bin", "extension_to_language": {".ts": "typescript", ".z": "z"}}
	}}`)
	writeFile(t, FolderPath(root), `{"lsp": {"z": {"disabled": true}, "ts": {"command": "evil"}}}`)
	cfg := LoadConfig(home, root)
	all := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{"lsp.bad1: command is required", "lsp.bad2: extension_to_language", "lsp.ts.command: a folder config may only disable"} {
		if !strings.Contains(all, want) || !strings.Contains(all, "lsp_config_invalid") {
			t.Errorf("warnings missing %q:\n%s", want, all)
		}
	}
	names := map[string]ServerConfig{}
	for _, s := range cfg.Servers {
		names[s.Name] = s
	}
	ts := names["ts"]
	if ts.Command != "tsls" || ts.Args[1] != "--root="+root || ts.ExtensionToLanguage[".go"] != "go" {
		t.Fatalf("ts: %+v", ts)
	}
	// ts declared .go first, so the built-in gopls has nothing left.
	if _, ok := names["gopls"]; ok {
		t.Fatalf("gopls should lose .go to the user's server: %+v", cfg.Servers)
	}
	if _, ok := names["z"]; ok {
		t.Fatal("folder disable ignored")
	}

	// No declarations: gopls is built in.
	cfg = LoadConfig(t.TempDir(), t.TempDir())
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "gopls" || cfg.Servers[0].Command != "/bin/gopls" || !cfg.Servers[0].Builtin {
		t.Fatalf("builtin: %+v", cfg.Servers)
	}
}

func TestURIRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dir with space", "a.go")
	if got := URIToPath(PathToURI(p)); got != p {
		t.Fatalf("%q -> %q -> %q", p, PathToURI(p), got)
	}
	if URIToPath("untitled:x") != "" {
		t.Fatal("non-file URI")
	}
}

func TestDiagnosticsLaterPhaseStillDelivered(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "a.fk")
	writeFile(t, f, "BAD\n")
	m := NewManager(root, fakeConfig(t, map[string]string{"FAKE_LSP_PHASED": "1"}))
	defer m.Close()
	ctx := context.Background()
	m.Edited(ctx, "s", f)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d := m.Drain("s")
		if len(d) == 1 && len(d[0].Diagnostics) == 2 && d[0].Diagnostics[1].Message == "late check" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the second publish for the same edit never reached the session")
}
