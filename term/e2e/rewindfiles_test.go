//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// `karya rewind` puts files back, not only the chat: the scripted model edits
// one file and creates another; the rewind restores the first, removes the
// second and names both. The folder is not a Git repo.
func TestRewindRestoresFilesInTheRealBinary(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		if c.afterTool() || !strings.Contains(c.lastUser(), "change the files") {
			return reply{text: "ok"}
		}
		return reply{calls: []toolCall{
			{name: "edit", args: map[string]any{"path": "keep.txt", "oldString": "before", "newString": "after"}},
			{name: "write", args: map[string]any{"path": "made.txt", "content": "new file"}},
		}}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	keep, made := filepath.Join(dir, "keep.txt"), filepath.Join(dir, "made.txt")
	if err := os.WriteFile(keep, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	first := e.runJSON(dir, "fake/m1", nil, "--bypass", "say hello")
	if first.code != 0 || first.Session == "" {
		t.Fatalf("first turn: code %d, session %q, stderr %s", first.code, first.Session, first.stderr)
	}
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--resume", first.Session, "change the files")
	if r.code != 0 {
		t.Fatalf("second turn: code %d, error %q, stderr %s", r.code, r.Error, r.stderr)
	}
	if b, _ := os.ReadFile(keep); string(b) != "after\n" {
		t.Fatalf("setup: edit did not run: keep.txt %q, tool calls %+v", b, r.ToolCalls)
	}
	if b, _ := os.ReadFile(made); string(b) != "new file" {
		t.Fatalf("setup: write did not run: made.txt %q, tool calls %+v", b, r.ToolCalls)
	}

	cmd := exec.Command(e.bin, "rewind", "1", "--resume", first.Session, "--dir", dir, "--json")
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("karya rewind: %v\n%s", err, out)
	}
	var rw struct {
		OK     bool   `json:"ok"`
		Prompt string `json:"prompt"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(out, &rw); err != nil || !rw.OK {
		t.Fatalf("karya rewind --json: %v\n%s", err, out)
	}
	if rw.Prompt != "change the files" {
		t.Errorf("prompt = %q, want the dropped one", rw.Prompt)
	}
	if b, _ := os.ReadFile(keep); string(b) != "before\n" {
		t.Errorf("keep.txt = %q, want it back to its content before the dropped prompt", b)
	}
	if _, err := os.Stat(made); !os.IsNotExist(err) {
		t.Errorf("made.txt still exists (err %v); the dropped prompt created it", err)
	}
	if !strings.Contains(rw.Output, "Restored 2 file(s): keep.txt, made.txt") {
		t.Errorf("rewind output does not name the restored files: %q", rw.Output)
	}
}
