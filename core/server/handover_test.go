package server

import (
	"context"
	"encoding/json"
	tn "github.com/muthuishere/toolnexus/golang"
	"os"
	"strings"
	"testing"
)

func TestHandoverWriteAndLoad(t *testing.T) {
	root := t.TempDir()
	if loadHandover(root) != "" {
		t.Fatal("no note yet")
	}
	path, err := writeHandover(root, "s1", "anthropic/x", "## Goal\nship it\n")
	if err != nil || path != HandoverPath(root) {
		t.Fatal(err, path)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "# Handover — ") || !strings.Contains(string(b), "karya --resume s1") || !strings.HasSuffix(string(b), "ship it\n") {
		t.Fatalf("note:\n%s", b)
	}
	sys := (&Toolnexus{system: "BASE", root: root}).systemFor()
	if !strings.HasPrefix(sys, "BASE\n\n# Environment") || !strings.Contains(sys, "\n\n# Handover from the previous session\n") || !strings.Contains(sys, "ship it") {
		t.Fatalf("system:\n%s", sys)
	}
	os.WriteFile(path, []byte(strings.Repeat("x", 40<<10)), 0o600)
	if s := loadHandover(root); !strings.HasSuffix(s, "…(truncated)") || len(s) > 25<<10 {
		t.Fatal("cap")
	}
}

func TestCrossmemOffIsNoop(t *testing.T) {
	t.Setenv("KARYA_CROSSMEM", "off")
	e := &Toolnexus{root: t.TempDir()}
	e.refreshCrossmem(context.Background())
	if e.crossmemSection() != "" {
		t.Fatal("crossmem section set while off")
	}
}

func TestScrubEmptyText(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": ""},
			map[string]any{"type": "tool_use", "id": "t1", "name": "skill", "input": map[string]any{"name": "karya"}},
		}},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text", "text": ""}}}, // nothing left: dropped
		map[string]any{"role": "user", "content": "go on"},
	}
	ov := scrubEmptyText(tn.BeforeLLMEvent{Messages: msgs}, nil)
	if ov == nil {
		t.Fatal("no override")
	}
	if got := len(ov.Messages[1].(map[string]any)["content"].([]any)); got != 1 {
		t.Fatalf("blocks after scrub = %d", got)
	}
	if len(ov.Messages) != 3 || ov.Messages[2].(map[string]any)["role"] != "user" {
		t.Fatalf("all-empty assistant message not dropped: %d messages", len(ov.Messages))
	}
	if len(msgs[1].(map[string]any)["content"].([]any)) != 2 {
		t.Fatal("original mutated")
	}
	if scrubEmptyText(tn.BeforeLLMEvent{Messages: msgs[:1]}, nil) != nil {
		t.Fatal("clean history should return nil")
	}
}

func TestPermissionDetail(t *testing.T) {
	for in, want := range map[string]string{
		`{"command":"ls   core | wc -l"}`:                "ls core | wc -l",
		`{"file_path":"/tmp/x.txt"}`:                     "/tmp/x.txt",
		`{"unknown":"x"}`:                                "",
		`not json`:                                       "",
		`{"command":"` + strings.Repeat("a", 400) + `"}`: strings.Repeat("a", 200) + "…",
	} {
		if got := permissionDetail(json.RawMessage(in)); got != want {
			t.Errorf("permissionDetail(%.40s) = %q, want %q", in, got, want)
		}
	}
}

func TestSystemForSkipsCrossmemForAgents(t *testing.T) {
	e := &Toolnexus{root: t.TempDir(), system: "SYS"}
	b := "\n\n# Recent sessions in this folder (crossmem)\nX"
	e.xmem.Store(&b)
	if s := e.systemForProvider(Provider{}); !strings.Contains(s, "crossmem") {
		t.Fatal("API models get the crossmem bundle")
	}
	for _, p := range []Provider{{ACP: []string{"kimi", "acp"}}, {Exec: []string{"agy"}}} {
		if s := e.systemForProvider(p); strings.Contains(s, "crossmem") || !strings.HasPrefix(s, "SYS\n\n# Environment") {
			t.Fatalf("agent provider got the bundle: %q", s)
		}
	}
}
