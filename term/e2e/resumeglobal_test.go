package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCrossmem is a crossmem stand-in on PATH: one Claude session in this folder
// and one subagent row (which must be filtered out), and an export that writes
// that session's question and answer. This test binary runs it when it is
// started under the name crossmem.
func fakeCrossmem(args []string) {
	switch cmd := append(args, "")[0]; cmd {
	case "list":
		fmt.Print(`[{"provider":"claude","id":"fake-claude-1","ref":"/x/fake-claude-1.jsonl","ago":"2 hours ago","firstQuestion":"fake first question","lastQuestion":"fake last question"},{"provider":"claude","id":"agent-helper","ref":"/x/subagents/agent-helper.jsonl","firstQuestion":"subagent noise"}]`)
	case "export":
		out := args[slices.Index(args, "--out")+1]
		if err := os.WriteFile(filepath.Join(out, "qa.jsonl"), []byte(`{"sessionId":"fake-claude-1","folder":"/x","q":"fake first question","a":"fake answer","time":"2026-11-20T10:00:00Z"}`+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintln(os.Stderr, "fake crossmem: unexpected", cmd)
		os.Exit(2)
	}
	os.Exit(0)
}

// recordingHTTP answers like fakeHTTP and keeps every request body, so a test
// can see what the model was sent.
func recordingHTTP(t *testing.T) (*httptest.Server, func() string) {
	var mu sync.Mutex
	var seen strings.Builder
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen.Write(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done.\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(s.Close)
	return s, func() string { mu.Lock(); defer mu.Unlock(); return seen.String() }
}

// TestResumeGlobalImportsAnotherAgentsSession starts the UI with --resume-global,
// picks the foreign row, and checks the import: a new Karya session is resumed,
// and the next prompt reaches the model with the imported question and answer.
func TestResumeGlobalImportsAnotherAgentsSession(t *testing.T) {
	bin := tempDir(t)
	exe, _ := os.Executable()
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	name := "crossmem"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), self, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, seen := recordingHTTP(t)
	r := startTUIArgs(t, config(t, srv.URL+"/v1"), "fakehttp/m1", "rg", " --resume-global",
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	deadline := time.Now().Add(20 * time.Second)
	for len(r.list()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the UI never registered its control socket")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The picker opens at start and lists the foreign session, not the subagent row.
	r.must("wait", "menu", "--timeout", "20s")
	m := r.menu()
	var labels []string
	for _, it := range m.Items {
		labels = append(labels, it)
	}
	if m.Kind != "picker" || !containsItem(labels, "fake first question") || containsItem(labels, "subagent noise") {
		t.Fatalf("resume picker: %+v", m)
	}

	// Pick it. The server imports the transcript and the UI resumes the new session.
	before := r.state().Session
	r.must("select", "fake first question")
	r.must("key", "enter")
	deadline = time.Now().Add(20 * time.Second)
	var s ctlState
	for s = r.state(); s.Session == "" || s.Session == before; s = r.state() {
		if time.Now().After(deadline) {
			t.Fatalf("after import the session should be the new one: now %q was %q\n%s", s.Session, before, r.screen())
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The next prompt goes out with the imported history in front of it.
	r.must("send", "what did we settle")
	r.must("wait", "idle", "--timeout", "30s")
	body := seen()
	for _, want := range []string{"[imported from claude session fake-claude-1.", "fake first question", "fake answer", "what did we settle", "another agent's transcript"} {
		if !strings.Contains(body, want) {
			t.Fatalf("model request lacks %q:\n%.2000s", want, body)
		}
	}
}

func containsItem(items []string, want string) bool {
	for _, it := range items {
		if strings.Contains(it, want) {
			return true
		}
	}
	return false
}
