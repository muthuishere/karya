package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestSubagentTypesFromFiles(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "reviewer.md"), []byte("---\nname: reviewer\ndescription: Reviews diffs\ntools: read, grep\n---\nYou review diffs."), 0o600)
	all := []tn.Tool{{Name: "read", Hints: &tn.ToolHints{ReadOnly: true}}, {Name: "grep", Hints: &tn.ToolHints{ReadOnly: true}}, {Name: "bash"}}
	got := map[string]subagentType{}
	for _, ty := range subagentTypes(all, []string{d}) {
		got[ty.Name] = ty
	}
	if len(got["general"].Tools) != 3 || len(got["explore"].Tools) != 2 {
		t.Fatalf("general %d explore %d", len(got["general"].Tools), len(got["explore"].Tools))
	}
	r := got["reviewer"]
	if r.Does != "Reviews diffs" || r.Soul != "You review diffs." || len(r.Tools) != 2 {
		t.Fatalf("reviewer = %+v", r)
	}
}

func TestTodoNudge(t *testing.T) {
	var n todoNudger
	open := map[string]any{"todos": []any{map[string]any{"id": "1", "text": "x", "completed": false}}}
	n.after("s", tn.AfterToolEvent{Name: "todowrite", Args: open})
	var hits int
	for i := 0; i < 25; i++ {
		if strings.Contains(n.after("s", tn.AfterToolEvent{Name: "read"}), "todo list") {
			hits++
		}
	}
	if hits != 2 {
		t.Fatalf("nudges in 25 calls = %d, want 2", hits)
	}
	done := map[string]any{"todos": []any{map[string]any{"id": "1", "text": "x", "completed": true}}}
	n.after("s", tn.AfterToolEvent{Name: "todowrite", Args: done})
	for i := 0; i < 25; i++ {
		if n.after("s", tn.AfterToolEvent{Name: "read"}) != "" {
			t.Fatal("nudged with no open items")
		}
	}
}

func TestTaskStopUnknownAndList(t *testing.T) {
	tool := taskStopTool()
	if r, _ := tool.Execute(map[string]any{}, nil); !strings.Contains(r.Output, "No background") {
		t.Fatalf("list = %q", r.Output)
	}
	stopped := false
	bgTasks.Store("bg-x", bgTask{cancel: func() { stopped = true }, prompt: "p"})
	defer bgTasks.Delete("bg-x")
	if r, _ := tool.Execute(map[string]any{"id": "bg-x"}, nil); r.IsError || !stopped {
		t.Fatalf("stop = %+v stopped=%v", r, stopped)
	}
}
