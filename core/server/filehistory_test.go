package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// openAIFileEdits answers "change files" by editing a.txt and creating
// new.txt, "change again" by editing a.txt once more, and anything else
// (tool results included) in text.
func openAIFileEdits(t *testing.T) *httptest.Server {
	call := func(i int, name, args string) string {
		return fmt.Sprintf(`{"index":%d,"id":"call-%s-%d","type":"function","function":{"name":%q,"arguments":%q}}`, i, name, i, name, args)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body: %v", err)
		}
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		text := fmt.Sprint(last["content"])
		var calls string
		switch {
		case last["role"] != "user":
		case strings.Contains(text, "change files"):
			calls = call(0, "edit", `{"path":"a.txt","oldString":"one","newString":"two"}`) + "," +
				call(1, "write", `{"path":"sub/new.txt","content":"made by the model"}`)
		case strings.Contains(text, "change again"):
			calls = call(0, "edit", `{"path":"a.txt","oldString":"two","newString":"three"}`)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls != "" {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[%s]},\"finish_reason\":\"tool_calls\"}]}\n\n", calls)
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1,\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Rewind puts files back, not only the chat: a file the dropped turns edited
// returns to its content before the earliest of them, and a file they created
// is removed. Karya's own history does it; the folder is not a Git repo.
func TestRewindRestoresFilesTheDroppedTurnsChanged(t *testing.T) {
	isolate(t)
	e, _, _ := newEngine(t, Provider{BaseURL: openAIFileEdits(t).URL, Style: tn.StyleOpenAI, Model: "test-model", KeyValue: "fake-key"})
	a, created := filepath.Join(e.root, "a.txt"), filepath.Join(e.root, "sub", "new.txt")
	if err := os.WriteFile(a, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}

	runTurn(t, e, "s1", "hello")
	runTurn(t, e, "s1", "change files")
	if read(a) != "two\n" || read(created) != "made by the model" {
		t.Fatalf("setup: the tools did not run: a.txt %q, new.txt %q", read(a), read(created))
	}
	runTurn(t, e, "s1", "change again")
	if read(a) != "three\n" {
		t.Fatalf("setup: second edit did not run: a.txt %q", read(a))
	}

	res, err := e.Rewind("s1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(a); got != "one\n" {
		t.Errorf("a.txt = %q, want its content before the two dropped turns", got)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Errorf("sub/new.txt still exists (err %v); the dropped turn created it", err)
	}
	if got := showPaths(e.root, res.Restored); got != "a.txt, sub/new.txt" {
		t.Errorf("restored = %q, want a.txt, sub/new.txt", got)
	}
	if out := rewindFiles(e.root, res); !strings.Contains(out, "Restored 2 file(s): a.txt, sub/new.txt") {
		t.Errorf("report %q does not name the restored files", out)
	}

	// The dropped turns are forgotten: a later rewind of "hello" restores nothing.
	res, err = e.Rewind("s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 0 || read(a) != "one\n" {
		t.Errorf("second rewind restored %v, a.txt %q", res.Restored, read(a))
	}
}

// A file over the size bound is not saved: rewind leaves it and says so.
func TestFileHistorySkipsLargeFilesAndRestoresDeleted(t *testing.T) {
	root := t.TempDir()
	f := newFileHistory(root)
	big, gone := filepath.Join(root, "big.bin"), filepath.Join(root, "gone.txt")
	os.WriteFile(big, make([]byte, maxSnapshotBytes+1), 0o644)
	os.WriteFile(gone, []byte("keep me"), 0o644)

	f.beginTurn("s", 4)
	if err := f.snapshot("s", changedPaths(root, "apply_patch", map[string]any{"patchText": "*** Begin Patch\n*** Delete File: gone.txt\n*** Update File: big.bin\n*** End Patch"})); err != nil {
		t.Fatal(err)
	}
	os.Remove(gone)
	os.WriteFile(big, []byte("small now"), 0o644)

	if r, _, _ := f.restore("s", 5); len(r) != 0 {
		t.Fatalf("a rewind that keeps the turn (cut after its start) restored %v", r)
	}
	restored, skipped, err := f.restore("s", 4)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(gone); string(b) != "keep me" || len(restored) != 1 {
		t.Errorf("deleted file not recreated: %q, restored %v", b, restored)
	}
	if len(skipped) != 1 || skipped[0] != big {
		t.Errorf("skipped = %v, want the file over the size bound", skipped)
	}
	if b, _ := os.ReadFile(big); string(b) != "small now" {
		t.Errorf("the skipped file was touched: %d bytes", len(b))
	}
}
