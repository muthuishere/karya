package thread

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

func TestCLIThreadHeadlessAgainstTestKaryad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()

	hold := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(hold) })
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		last := ""
		if len(req.Messages) > 0 {
			last, _ = req.Messages[len(req.Messages)-1]["content"].(string)
		}
		if last == "hold" { // a turn that is still working
			<-hold
		}
		w.Header().Set("Content-Type", "text/event-stream")
		c1, _ := json.Marshal(map[string]any{
			"id": "c1", "object": "chat.completion.chunk", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "cli-reply:" + last}}},
		})
		c2, _ := json.Marshal(map[string]any{
			"id": "c1", "object": "chat.completion.chunk", "model": "fake",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		})
		_, _ = w.Write([]byte("data: " + string(c1) + "\n\ndata: " + string(c2) + "\n\ndata: [DONE]\n\n"))
	}))
	defer llm.Close()
	defer letGo() // runs before llm.Close, which waits for the call

	ln, err := server.Listen()
	if err != nil {
		t.Fatal(err)
	}
	tok := portfile.NewToken()
	store := tn.NewInMemoryConversationStore()
	srv := server.New(tok, server.MemorySessions(store))
	if _, err := portfile.Write(portfile.Info{V: wire.Version, Dir: dir, Addr: ln.Addr().String(), Token: tok, PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { portfile.Remove(dir, os.Getpid()) })

	eng2, err := server.NewToolnexus(t.Context(), dir, server.Provider{
		BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyValue: "k",
	}, loader.Config{}, store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng2.Close)
	srv.SetEngine(eng2, nil)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Shutdown(2 * time.Second) })

	runCLI := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		full := append([]string{args[0], "--dir", dir, "--no-spawn", "--session", "s-cli"}, args[1:]...)
		code := run(full, &out, &errb, nil)
		return code, out.String(), errb.String()
	}

	// 1. Default spawn runs in background.
	code, out, errb := runCLI("spawn", "--name", "bg1", "--json", "hello-bg")
	if code != 0 || !strings.Contains(out, "in background") {
		t.Fatalf("bg spawn: code=%d out=%q err=%q", code, out, errb)
	}
	time.Sleep(150 * time.Millisecond)

	// 2. Explicit --foreground spawn returns reply directly.
	code, out, errb = runCLI("spawn", "--name", "fg1", "--foreground", "--json", "hello-fg")
	if code != 0 || !strings.Contains(out, "cli-reply:hello-fg") {
		t.Fatalf("fg spawn: code=%d out=%q err=%q", code, out, errb)
	}

	// 3. List --json returns both threads with metadata.
	code, out, errb = runCLI("list", "--json")
	if code != 0 {
		t.Fatalf("list: code=%d err=%q", code, errb)
	}
	var listResp server.ThreadOpResponse
	if err := json.Unmarshal([]byte(out), &listResp); err != nil || len(listResp.Threads) != 2 {
		t.Fatalf("list json: err=%v resp=%+v", err, listResp)
	}

	// 4. Send --foreground + read --json + archive preserves transcript.
	code, out, errb = runCLI("send", "--foreground", "--json", "fg1", "follow-up")
	if code != 0 || !strings.Contains(out, "cli-reply:follow-up") {
		t.Fatalf("send: code=%d out=%q err=%q", code, out, errb)
	}
	code, out, errb = runCLI("archive", "--json", "fg1")
	if code != 0 {
		t.Fatalf("archive: code=%d out=%q err=%q", code, out, errb)
	}
	code, out, errb = runCLI("read", "--json", "fg1")
	if code != 0 || !strings.Contains(out, "status=archived") || !strings.Contains(out, "cli-reply:follow-up") {
		t.Fatalf("read after archive: code=%d out=%q err=%q", code, out, errb)
	}

	// 5. Unknown thread exits non-zero with clear error.
	code, _, errb = runCLI("read", "no-such-thread")
	if code == 0 || !strings.Contains(strings.ToLower(errb), "thread") {
		t.Fatalf("expected clear error for unknown thread: code=%d err=%q", code, errb)
	}

	// 5b. Without --session, a thread's id is looked up in the folder's other
	// sessions; a name, or an id nobody has, says where it looked.
	id := listResp.Threads[0].ID
	noSession := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(append([]string{args[0], "--dir", dir, "--no-spawn"}, args[1:]...), &out, &errb, nil)
		return code, out.String(), errb.String()
	}
	if code, out, errb = noSession("read", "--json", id); code != 0 || !strings.Contains(out, "cli-reply:hello-bg") {
		t.Fatalf("read by id: code=%d out=%q err=%q", code, out, errb)
	}
	if code, out, errb = noSession("send", "--foreground", id, "elsewhere"); code != 0 || !strings.Contains(out, "cli-reply:elsewhere") {
		t.Fatalf("send by id: code=%d out=%q err=%q", code, out, errb)
	}
	for _, args := range [][]string{{"read", "fg1"}, {"send", "thr-00000000", "x"}, {"stop", "fg1"}, {"archive", "fg1"}, {"watch", "fg1"}} {
		if code, _, errb = noSession(args...); code == 0 || !strings.Contains(errb, `session "default"`) || !strings.Contains(errb, "--session") {
			t.Fatalf("%v: code=%d err=%q", args, code, errb)
		}
	}
	// A session given is the only one searched.
	var eout, eerr bytes.Buffer
	if code = run([]string{"read", "--dir", dir, "--no-spawn", "--session", "s-other", id}, &eout, &eerr, nil); code == 0 || !strings.Contains(eerr.String(), `session "s-other"`) {
		t.Fatalf("another session given: code=%d err=%q", code, eerr.String())
	}
	for _, sub := range []string{"list", "spawn", "send", "read", "watch", "stop", "archive"} {
		if !regexp.MustCompile(`(?m)^  ` + sub + ` .*--session`).MatchString(usage) {
			t.Errorf("the help does not show --session for %s", sub)
		}
	}

	// 6. A working thread takes a message, says so, and reads it as the
	// command line's, not the user's.
	if code, out, errb = runCLI("spawn", "--name", "busy", "hold"); code != 0 {
		t.Fatalf("spawn: code=%d out=%q err=%q", code, out, errb)
	}
	code, out, errb = runCLI("send", "busy", "use", "port", "8123")
	if code != 0 || !strings.HasPrefix(out, "Queued for thread") {
		t.Fatalf("send to a working thread: code=%d out=%q err=%q", code, out, errb)
	}
	if _, out, _ = runCLI("list"); !strings.Contains(out, "waiting=1") {
		t.Fatalf("list: %q", out)
	}
	letGo()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, out, _ = runCLI("read", "--json", "busy")
		if strings.Contains(out, "from the command line") && strings.Contains(out, "use port 8123") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the thread did not read it: %s", out)
		}
	}
}
