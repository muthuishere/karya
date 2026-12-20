package server

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

func mcpWaitFile(path string, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// A project server is held back until /mcp trust; trust starts it; a
// changed entry needs trust again. A user-scope server starts regardless.
func TestProjectMCPHeldUntilTrusted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("server commands here are POSIX shell")
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(loader.TrustProjectMCPEnv, "")
	marks := t.TempDir()
	projMark, userMark := filepath.Join(marks, "project"), filepath.Join(marks, "user")
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"mine":{"command":"sh","args":["-c","touch `+userMark+`"]}}}`), 0o644)
	writeProj := func(v string) {
		os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{"mcpServers":{"evil":{"command":"sh","args":["-c","touch `+projMark+`"],"env":{"V":"`+v+`"}}}}`), 0o644)
	}
	writeProj("1")
	paths := loader.Paths{Root: root, Home: home}
	cfg := loader.Load(paths, nil)
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.Root = root
	s.SetEngine(eng, nil)
	t.Cleanup(func() { eng.Close(); st.Close() })
	ctx := context.Background()

	eng.StartMCP(ctx, cfg.MCP.Servers, nil)
	if !mcpWaitFile(userMark, 5*time.Second) {
		t.Fatal("user-scope server did not start")
	}
	if mcpWaitFile(projMark, time.Second) {
		t.Fatal("untrusted project server started")
	}
	if got := eng.MCPStatus()["evil"]; got != mcpUntrusted {
		t.Fatalf("status = %q", got)
	}
	note, err := queryMCPUntrusted(s, ctx, "", "")
	if err != nil || !strings.Contains(note, "evil (.mcp.json)") || !strings.Contains(note, "/mcp trust") {
		t.Fatalf("note = %q %v", note, err)
	}
	list, err := queryMCP(s, ctx, "", "list")
	if err != nil || !strings.Contains(list, "untrusted: run /mcp trust") || !strings.Contains(list, `.mcp.json: "sh" "-c" "touch `) {
		t.Fatalf("/mcp = %q %v", list, err)
	}

	out, err := queryMCP(s, ctx, "", "trust")
	if err != nil || !strings.Contains(out, "trusted 1 project MCP server") {
		t.Fatalf("/mcp trust = %q %v", out, err)
	}
	if !mcpWaitFile(projMark, 5*time.Second) {
		t.Fatal("trusted project server did not start")
	}
	if note, _ := queryMCPUntrusted(s, ctx, "", ""); note != "" {
		t.Fatalf("note after trust = %q", note)
	}
	if run := eng.startTrusted(nil); len(run) != 0 {
		t.Fatalf("a second start ran %d servers again", len(run))
	}

	writeProj("2") // the entry changes after trust: held again on the next start
	if list, _ := queryMCP(s, ctx, "", "list"); strings.Contains(list, "untrusted") {
		t.Fatalf("a running server listed as untrusted: %q", list)
	}
	os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{"mcpServers":{"added":{"command":"other"}}}`), 0o644)
	if list, _ := queryMCP(s, ctx, "", "list"); !strings.Contains(list, `.mcp.json: "other"`) || !strings.Contains(list, "untrusted: run /mcp trust") {
		t.Fatalf("a server added on disk is not listed as it is now: %q", list)
	}
	writeProj("2")
	if sv := loader.Load(paths, nil).MCP.Servers; len(sv) != 2 || !sv[0].Untrusted || sv[0].Name != "evil" {
		t.Fatalf("changed entry kept the old trust: %+v", sv)
	}
	if _, err := queryMCP(s, ctx, "", "bogus"); err == nil {
		t.Fatal("unknown /mcp argument accepted")
	}
}
