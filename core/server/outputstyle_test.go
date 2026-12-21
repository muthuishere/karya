package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

func styleServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s := New("tok", nil)
	s.Root = t.TempDir()
	return s
}

func TestOutputStyleAttachOnceThenAfterCompaction(t *testing.T) {
	s := styleServer(t)
	if got := s.withSessionContext("s1", "hi"); got != "hi" {
		t.Fatalf("default style injected something: %q", got)
	}
	if _, err := queryOutputStyle(s, context.Background(), "s1", "concise"); err != nil {
		t.Fatal(err)
	}
	p := s.withSessionContext("s1", "next")
	if !strings.Contains(p, `output style "concise"`) || !strings.HasSuffix(p, "\n\nnext") {
		t.Fatalf("style not attached: %q", p)
	}
	if p := s.withSessionContext("s1", "again"); p != "again" {
		t.Fatalf("style attached twice: %q", p)
	}
	s.sessionCompacted("s1")
	if p := s.withSessionContext("s1", "after"); !strings.Contains(p, `"concise"`) {
		t.Fatalf("style not re-attached after compaction: %q", p)
	}
	if _, err := queryOutputStyle(s, context.Background(), "s1", "default"); err != nil {
		t.Fatal(err)
	}
	if p := s.withSessionContext("s1", "x"); !strings.Contains(p, "back to the default") {
		t.Fatalf("switch back to default not said: %q", p)
	}
	// Another session is untouched by s1's choice.
	if p := s.withSessionContext("s2", "y"); p != "y" {
		t.Fatalf("s2 got %q", p)
	}
}

func TestOutputStyleFilesDefaultsAndList(t *testing.T) {
	s := styleServer(t)
	home, _ := os.UserHomeDir()
	os.MkdirAll(filepath.Join(home, ".karya", "output-styles"), 0o700)
	os.WriteFile(filepath.Join(home, ".karya", "output-styles", "Pirate.md"), []byte("---\ndescription: talk like a pirate\n---\nAnswer like a pirate."), 0o600)
	os.MkdirAll(filepath.Join(s.Root, ".karya"), 0o700)
	os.WriteFile(filepath.Join(s.Root, ".karya", "karya.json"), []byte(`{"outputStyle":"pirate"}`), 0o600)

	out, err := queryOutputStyle(s, context.Background(), "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(out, "\n")
	if first != "output style: pirate" || !strings.Contains(out, "* pirate") || !strings.Contains(out, "talk like a pirate") {
		t.Fatalf("list:\n%s", out)
	}
	if p := s.withSessionContext("s1", "q"); !strings.Contains(p, "Answer like a pirate.") {
		t.Fatalf("default style from karya.json not used: %q", p)
	}
	if _, err := queryOutputStyle(s, context.Background(), "s1", "nope"); err == nil {
		t.Fatal("unknown style accepted")
	}
	if _, err := queryOutputStyle(s, context.Background(), "", "concise"); err == nil {
		t.Fatal("switch with no session accepted")
	}
}

func TestRenameNoteRidesNextTurnOnly(t *testing.T) {
	s := styleServer(t)
	if _, err := queryRename(s, context.Background(), "s1", "  fix   login "); err != nil {
		t.Fatal(err)
	}
	if p := s.withSessionContext("s1", "go"); !strings.Contains(p, `The user named this session "fix login".`) {
		t.Fatalf("rename note missing: %q", p)
	}
	if p := s.withSessionContext("s1", "go"); p != "go" {
		t.Fatalf("rename note repeated: %q", p)
	}
}

// End to end through a real turn loop with compaction: the style is in the
// saved user messages of turn 1 and of the first turn after a compaction,
// not in between; the pinned system prompt is never changed.
func TestOutputStyleSurvivesCompactionE2E(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	long := strings.Repeat("a long answer line. ", 80)
	var root string
	h := startP(t, reply{texts: []string{long}}, reply{}, compactProvider(t, 150), func(s *Server) {
		root = t.TempDir()
		os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
		os.WriteFile(filepath.Join(root, ".karya", "karya.json"), []byte(`{"outputStyle":"concise"}`), 0o600)
		s.Root = root
	})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "turn one"})
	d := c.until(wire.KindDone)
	sid := d[len(d)-1].Session
	sys1 := pinnedSystem(t, h, sid)
	if sys1 == "" {
		t.Fatal("no pinned system prompt to compare")
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "turn two", Session: sid})
	compacted := false
	for _, f := range c.until(wire.KindDone) {
		compacted = compacted || f.Kind == wire.KindCompacted
	}
	if !compacted {
		t.Fatal("turn two did not compact; the test needs it to")
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "turn three", Session: sid})
	c.until(wire.KindDone)
	log, _ := os.ReadFile(filepath.Join(h.storeDir, sid+".jsonl"))
	users := userLines(string(log))
	want := map[string]bool{"turn one": true, "turn two": false, "turn three": true}
	for p, styled := range want {
		got, ok := users[p]
		if !ok {
			t.Fatalf("prompt %q not saved; log:\n%s", p, log)
		}
		if got != styled {
			t.Fatalf("prompt %q styled=%v, want %v", p, got, styled)
		}
	}
	if sys3 := pinnedSystem(t, h, sid); sys3 != sys1 {
		t.Fatal("the session's system prompt changed")
	}
}

// userLines maps each prompt to whether its saved line carries the style block.
func userLines(log string) map[string]bool {
	out := map[string]bool{}
	for _, l := range strings.Split(log, "\n") {
		for _, p := range []string{"turn one", "turn two", "turn three"} {
			if strings.Contains(l, p) && strings.Contains(l, `"role":"user"`) {
				out[p] = out[p] || strings.Contains(l, "concise")
			}
		}
	}
	return out
}

func pinnedSystem(t *testing.T, h *harness, sid string) string {
	t.Helper()
	e, ok := h.srv.engine.(*Toolnexus)
	if !ok {
		t.Fatal("not a Toolnexus engine")
	}
	v, _ := e.sys.Load(sid)
	sp, _ := v.(*sessPrompt)
	if sp == nil {
		return ""
	}
	return sp.System
}
