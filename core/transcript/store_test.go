package transcript

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

var _ tn.ConversationStore = (*Store)(nil)

func m(role, text string) any { return map[string]any{"role": role, "content": text} }

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, Options{Sync: SyncEvery})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func logLines(t *testing.T, dir, id string) int {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); n++ {
	}
	return n
}

func mustGet(t *testing.T, s *Store, id string) []any {
	t.Helper()
	got, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExtendAppendsOnlyNewMessages(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	a := []any{m("system", "sys"), m("user", "hi")}
	b := append(append([]any{}, a...), m("assistant", "hello"), m("user", "more"))
	if err := s.Save("s1", a); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("s1", b); err != nil {
		t.Fatal(err)
	}
	if n := logLines(t, dir, "s1"); n != 4 {
		t.Fatalf("log lines = %d, want 4", n)
	}
	if got := mustGet(t, open(t, dir), "s1"); !reflect.DeepEqual(got, b) {
		t.Fatalf("got %v", got)
	}
}

func TestCompactionKeepsFullLogAndRestoresActiveOnce(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	full := []any{m("system", "sys"), m("user", "q1"), m("assistant", "a1"), m("user", "q2"), m("assistant", "a2")}
	if err := s.Save("s1", full); err != nil {
		t.Fatal(err)
	}
	// Compactor output: system, summary, retained tail, plus a new message this turn.
	compacted := []any{m("system", "sys"), m("user", "SUMMARY"), m("user", "q2"), m("assistant", "a2"), m("user", "q3")}
	if err := s.Save("s1", compacted); err != nil {
		t.Fatal(err)
	}
	if n := logLines(t, dir, "s1"); n != 7 { // 5 originals + summary + q3
		t.Fatalf("log lines = %d, want 7", n)
	}
	// Restart: active context is the compacted list exactly once.
	s2 := open(t, dir)
	if got := mustGet(t, s2, "s1"); !reflect.DeepEqual(got, compacted) {
		t.Fatalf("active after restart = %v", got)
	}
	// A later turn extends the compacted list: only the truly new message is logged.
	next := append(append([]any{}, compacted...), m("assistant", "a3"))
	if err := s2.Save("s1", next); err != nil {
		t.Fatal(err)
	}
	if n := logLines(t, dir, "s1"); n != 8 {
		t.Fatalf("log lines = %d, want 8", n)
	}
	if got := mustGet(t, open(t, dir), "s1"); !reflect.DeepEqual(got, next) {
		t.Fatalf("active = %v", got)
	}
}

func TestRepeatedCompactionBumpsRev(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Save("s1", []any{m("system", "sys"), m("user", "q1"), m("assistant", "a1")})
	s.Save("s1", []any{m("system", "sys"), m("user", "S1")})
	s.Save("s1", []any{m("system", "sys"), m("user", "S2")})
	if s.ss["s1"].rev != 2 {
		t.Fatalf("rev = %d", s.ss["s1"].rev)
	}
	if n := logLines(t, dir, "s1"); n != 5 {
		t.Fatalf("log lines = %d, want 5", n)
	}
	if got := mustGet(t, open(t, dir), "s1"); !reflect.DeepEqual(got, []any{m("system", "sys"), m("user", "S2")}) {
		t.Fatalf("active = %v", got)
	}
}

func TestCrashBetweenLogAndSnapshotLosesNothing(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	full := []any{m("system", "sys"), m("user", "q1"), m("assistant", "a1")}
	s.Save("s1", full)
	s.Save("s1", []any{m("system", "sys"), m("user", "SUMMARY"), m("user", "q2")})
	s.Close()
	// Simulate the crash: the second snapshot never landed.
	os.Remove(filepath.Join(dir, "s1.snapshot.json"))
	got := mustGet(t, open(t, dir), "s1")
	want := []any{m("system", "sys"), m("user", "q1"), m("assistant", "a1"), m("user", "SUMMARY"), m("user", "q2")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestTornLastLineIsInterruptedAndCut(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Save("s1", []any{m("user", "q1"), m("assistant", "a1")})
	s.Close()
	f, _ := os.OpenFile(filepath.Join(dir, "s1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"seq":2,"msg":{"role":"assi`)
	f.Close()

	s2 := open(t, dir)
	list, _ := s2.List()
	if len(list) != 1 || !list[0].Interrupted {
		t.Fatalf("list = %+v", list)
	}
	got := mustGet(t, s2, "s1")
	if !s2.Interrupted("s1") || len(got) != 2 {
		t.Fatalf("interrupted=%v got=%v", s2.Interrupted("s1"), got)
	}
	if err := s2.Save("s1", append(got, m("user", "q2"))); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, open(t, dir), "s1"); len(got) != 3 {
		t.Fatalf("after recovery got %v", got)
	}
}

func TestListNewestFirstAndDelete(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	s.Save("old", []any{m("user", "x")})
	s.Save("new", []any{m("user", "y")})
	past := mustStat(t, filepath.Join(dir, "new.jsonl")).ModTime().Add(-1e9)
	os.Chtimes(filepath.Join(dir, "old.jsonl"), past, past)
	list, err := s.List()
	if err != nil || len(list) != 2 || list[0].ID != "new" {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if err := s.Delete("new"); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, "new"); got != nil {
		t.Fatalf("deleted id returned %v", got)
	}
	if err := s.Delete("missing"); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundFlushReportsNoError(t *testing.T) {
	s, _ := Open(t.TempDir(), Options{})
	defer s.Close()
	for i := 0; i < 50; i++ {
		msgs := make([]any, i+1)
		for j := range msgs {
			msgs[j] = m("user", string(rune('a'+j%26)))
		}
		if err := s.Save("s1", msgs); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush("s1"); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidID(t *testing.T) {
	s := open(t, t.TempDir())
	for _, id := range []string{"", "..", "a/b", "x y"} {
		if err := s.Save(id, nil); err == nil {
			t.Fatalf("id %q accepted", id)
		}
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestLockExcludesSecondWriter(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir, Options{Lock: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{Lock: true}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open err = %v, want ErrLocked", err)
	}
	a.Close()
	b, err := Open(dir, Options{Lock: true})
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	b.Close()
}

func TestThreadKeyPersistsUnderSessionThreadsDir(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Save("sess-1", []any{m("user", "main")}); err != nil {
		t.Fatal(err)
	}
	key := "sess-1::thread::thr-abc"
	if err := s.Save(key, []any{m("user", "first"), m("assistant", "reply1")}); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(dir, "sess-1", "threads", "thr-abc.jsonl")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected thread log at %s: %v", wantPath, err)
	}
	got := mustGet(t, s, key)
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2", len(got))
	}
	// List must only return top-level sessions, never thread transcripts.
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "sess-1" {
		t.Fatalf("List() = %+v, want only [sess-1]", list)
	}
	// Invalid thread keys are rejected.
	for _, bad := range []string{"sess-1::thread::..", "::thread::thr-1", "sess-1::thread::", "a/b::thread::c"} {
		if err := s.Save(bad, nil); err == nil {
			t.Fatalf("invalid thread key %q accepted", bad)
		}
	}
}
