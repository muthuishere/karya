package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

func fastWatches(t *testing.T) {
	f, h, e, d := minFileEvery, minHTTPEvery, minEvery, cmdDebounce
	minFileEvery, minHTTPEvery, minEvery, cmdDebounce = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { minFileEvery, minHTTPEvery, minEvery, cmdDebounce = f, h, e, d })
}

// waitTurn reads until a queued frame matching want, then that turn's done.
func waitTurn(t *testing.T, c *client, want string) wire.Frame {
	t.Helper()
	var q wire.Frame
	for {
		f := c.recv()
		if f.Kind == wire.KindQueued && strings.Contains(f.Text, want) {
			q = f
		}
		if q.Turn != 0 && f.Kind == wire.KindDone && f.Turn == q.Turn {
			if f.Status != wire.StatusOK {
				t.Fatalf("watch turn done %+v", f)
			}
			return q
		}
	}
}

func TestFileWatchStartsTurnWithChange(t *testing.T) {
	fastWatches(t)
	h := start(t, reply{texts: []string{"noted"}}, reply{})
	h.srv.Root = h.root
	path := filepath.Join(h.root, "status.txt")
	os.WriteFile(path, []byte("build: green\n"), 0o600)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	d := c.until(wire.KindDone)
	sid := d[len(d)-1].Session

	id, err := h.srv.AddWatch(sid, ModeBypass, WatchSpec{Kind: "file", Target: "status.txt", Prompt: "tell me if the build broke"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond) // baseline taken
	os.WriteFile(path, []byte("build: red\n"), 0o600)
	q := waitTurn(t, c, "[watch "+id+"]")
	for _, s := range []string{"- build: green", "+ build: red", "Task: tell me if the build broke"} {
		if !strings.Contains(q.Text, s) {
			t.Fatalf("prompt lacks %q:\n%s", s, q.Text)
		}
	}
	if ws := h.srv.Watches(sid); len(ws) != 1 || ws[0].Fired != 1 {
		t.Fatalf("watches = %+v", ws)
	}
	if h.srv.IdleFor() != 0 {
		t.Fatal("a running watch must keep the server from idling out")
	}
	if err := h.srv.RemoveWatch(sid, id); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.RemoveWatch("other-session", "w99"); err == nil {
		t.Fatal("removed a watch that does not exist")
	}
}

func TestHTTPWatchSeesStatusAndBody(t *testing.T) {
	fastWatches(t)
	var down atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, `{"ok":false}`, http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	h := start(t, reply{texts: []string{"noted"}}, reply{})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	d := c.until(wire.KindDone)
	sid := d[len(d)-1].Session
	if _, err := h.srv.AddWatch(sid, ModeBypass, WatchSpec{Kind: "http", Target: "ftp://x", Prompt: "p"}); err == nil {
		t.Fatal("non-http URL accepted")
	}
	if _, err := h.srv.AddWatch(sid, ModeBypass, WatchSpec{Kind: "http", Target: api.URL, Prompt: "check the API"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	down.Store(true)
	q := waitTurn(t, c, "[watch")
	if !strings.Contains(q.Text, "HTTP status 200 -> 503") {
		t.Fatalf("prompt:\n%s", q.Text)
	}
}

func TestMessageBetweenAgents(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	a := start(t, reply{texts: []string{"sent"}}, reply{})
	b := start(t, reply{texts: []string{"got it"}}, reply{})
	for _, h := range []*harness{a, b} {
		root, _ := portfile.Canonical(h.root)
		h.srv.Root = root
		if _, err := portfile.Write(portfile.Info{V: wire.Version, PID: os.Getpid(), Addr: h.addr, Dir: root, Token: "tok", Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	host := &Host{S: a.srv, Session: "sender-1", Mode: ModeDefault}
	as, err := host.Agents(context.Background())
	if err != nil || len(as) != 2 {
		t.Fatalf("agents = %+v err %v", as, err)
	}
	// B watches for incoming turns.
	watcher := b.dial(t)
	out, err := host.Send(context.Background(), b.srv.Root, "", "please run the tests")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "delivered to "+b.srv.Root) {
		t.Fatalf("send = %q", out)
	}
	sid := strings.Fields(strings.SplitN(out, "session ", 2)[1])[0]
	watcher.send(wire.Frame{Kind: wire.KindAttach, Session: sid})
	for {
		f := watcher.recv()
		if f.Kind == wire.KindDone && f.Status == wire.StatusOK {
			break
		}
	}
	msgs, _ := b.store.Get(sid)
	all := ""
	for _, m := range msgs {
		all += strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(fmtAny(m), "\n", " "), "  ", " "))
	}
	if !strings.Contains(all, "please run the tests") || !strings.Contains(all, a.srv.Root) {
		t.Fatalf("B's transcript lacks the message or the sender: %s", all)
	}
	// Folder names resolve too; unknown ones fail clearly.
	if _, err := host.Send(context.Background(), "no-such-folder", "", "x"); err == nil {
		t.Fatal("unknown folder accepted")
	}
}

func fmtAny(v any) string { return fmt.Sprint(v) }

func TestCommandWatchFiresOnMatchingLinesAndExit(t *testing.T) {
	fastWatches(t)
	h := start(t, reply{texts: []string{"noted"}}, reply{})
	h.srv.Root = h.root
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	d := c.until(wire.KindDone)
	sid := d[len(d)-1].Session
	cmd := "echo ok one; echo ERROR disk full; echo ok two; sleep 0.3"
	if _, err := h.srv.AddWatch(sid, ModeBypass, WatchSpec{Kind: "command", Target: cmd, Filter: "ERROR", Prompt: "investigate errors"}); err != nil {
		t.Fatal(err)
	}
	q := waitTurn(t, c, "printed:")
	if !strings.Contains(q.Text, "printed:\nERROR disk full\n") || strings.Contains(q.Text, "\nok one") {
		t.Fatalf("filtered output wrong:\n%s", q.Text)
	}
	q = waitTurn(t, c, "exited")
	if !strings.Contains(q.Text, "exit 0") {
		t.Fatalf("exit fire:\n%s", q.Text)
	}
	if len(h.srv.Watches(sid)) != 0 {
		t.Fatal("command watch not removed after exit")
	}
}

func TestEveryWatchAndPersistence(t *testing.T) {
	fastWatches(t)
	h := start(t, reply{texts: []string{"noted"}}, reply{})
	h.srv.Root = h.root
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	d := c.until(wire.KindDone)
	sid := d[len(d)-1].Session
	id, err := h.srv.AddWatch(sid, ModeBypass, WatchSpec{Kind: "every", Prompt: "check the queue"})
	if err != nil {
		t.Fatal(err)
	}
	waitTurn(t, c, "scheduled run")
	// Saved: a new server for the same folder restarts it with the same id.
	s2 := New("tok", h.srv.Sessions)
	s2.Root = h.root
	defer s2.Shutdown(time.Second)
	if n := s2.LoadWatches(); n != 1 {
		t.Fatalf("reloaded %d watches", n)
	}
	if ws := s2.Watches(sid); len(ws) != 1 || ws[0].ID != id || ws[0].Kind != "every" {
		t.Fatalf("reloaded %+v", ws)
	}
	if id2, _ := s2.AddWatch(sid, ModeBypass, WatchSpec{Kind: "every", Prompt: "x"}); id2 == id {
		t.Fatal("new watch reused a saved id")
	}
	h.srv.RemoveWatch(sid, id)
}

func TestWatchSendToAnotherAgent(t *testing.T) {
	fastWatches(t)
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	a := start(t, reply{texts: []string{"a"}}, reply{})
	b := start(t, reply{texts: []string{"b got it"}}, reply{})
	for _, h := range []*harness{a, b} {
		root, _ := portfile.Canonical(h.root)
		h.srv.Root = root
		portfile.Write(portfile.Info{V: wire.Version, PID: os.Getpid(), Addr: h.addr, Dir: root, Token: "tok", Started: time.Now()})
	}
	path := filepath.Join(a.srv.Root, "x.txt")
	os.WriteFile(path, []byte("v1"), 0o600)
	if _, err := a.srv.AddWatch("sess-a", ModeBypass, WatchSpec{Kind: "file", Target: "x.txt", Prompt: "tell b", SendTo: b.srv.Root}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	os.WriteFile(path, []byte("v2"), 0o600)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ids, _ := b.srv.Sessions.IDs()
		for _, id := range ids {
			msgs, _ := b.store.Get(id)
			if strings.Contains(fmt.Sprint(msgs), "+ v2") && strings.Contains(fmt.Sprint(msgs), a.srv.Root) {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("b never received the watch event from a")
}
