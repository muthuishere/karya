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
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// scripted is a fake OpenAI-style provider: request i gets steps[i] (a tool
// call as name+args, or text when name is ""), and every body is kept.
func scripted(t *testing.T, steps [][2]string) (*httptest.Server, func() []map[string]any) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		mu.Lock()
		i := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		step := [2]string{"", "done"}
		if i < len(steps) {
			step = steps[i]
		}
		if step[0] != "" {
			args, _ := json.Marshal(step[1])
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", i, step[0], args)
		} else {
			b, _ := json.Marshal(step[1])
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}]}\n\n", b)
		}
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1,\"total_tokens\":11}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), bodies...)
	}
}

// fakeLSPHome declares the test binary (TestMain, KARYA_FAKE_LSP=1) as the
// language server for .fk files in a machine config, and turns LSP on.
func fakeLSPHome(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cfg := map[string]any{"lsp": map[string]any{"fake": map[string]any{
		"command": exe, "env": map[string]string{"KARYA_FAKE_LSP": "1"},
		"extension_to_language": map[string]string{".fk": "fake"}}}}
	b, _ := json.Marshal(cfg)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o755)
	if err := os.WriteFile(filepath.Join(home, ".karya", "karya.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("KARYA_LSP", "")
	t.Setenv("KARYA_LSP_DIAG_WAIT_MS", "5000")
}

// An edit through the write tool reaches the language server, and its fresh
// diagnostics come back with the tool result the model sees next; the lsp
// tool itself is deferred and read-only.
func TestLSPEditDiagnosticsAndDeferredTool(t *testing.T) {
	fakeLSPHome(t)
	call := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	srv, bodies := scripted(t, [][2]string{
		{"write", call(map[string]any{"path": "a.fk", "content": "fine\n"})},
		{"call_tool", call(map[string]any{"name": "lsp", "arguments": map[string]any{"operation": "document_symbol", "file_path": "a.fk"}})},
		{"write", call(map[string]any{"path": "a.fk", "content": "x\n  BAD\n"})},
	})
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", KeyValue: "fake-key"})
	if e.lsp == nil {
		t.Fatal("lsp manager not built from the machine config")
	}
	var lspTool *tn.Tool
	for _, tl := range e.Toolkit().Tools() {
		if tl.Name == "lsp" {
			lspTool = &tl
		}
	}
	if lspTool == nil || lspTool.Hints == nil || !lspTool.Hints.ReadOnly {
		t.Fatalf("lsp tool missing or not read-only: %+v", lspTool)
	}
	runTurn(t, e, "s1", "edit it")

	if plan := e.ToolPlan("s1"); plan["lsp"] != tn.TierDeferred {
		t.Fatalf("lsp tier = %q, want deferred", plan["lsp"])
	}
	bs := bodies()
	if len(bs) != 4 {
		t.Fatalf("requests = %d, want 4", len(bs))
	}
	if strings.Contains(call(bs[0]["tools"]), `"lsp"`) {
		t.Fatal("the deferred lsp tool was sent with the first request")
	}
	msgs, _ := bs[3]["messages"].([]any)
	var toolOut []string
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] == "tool" {
			toolOut = append(toolOut, fmt.Sprint(mm["content"]))
		}
	}
	if len(toolOut) != 3 {
		t.Fatalf("tool results: %q", toolOut)
	}
	if !strings.Contains(toolOut[1], "Outer (Struct)") {
		t.Fatalf("lsp result: %q", toolOut[1])
	}
	if !strings.Contains(toolOut[2], "<diagnostics>") || !strings.Contains(toolOut[2], "a.fk:\n  2:3 Warning: found BAD [fake]") {
		t.Fatalf("write result has no fresh diagnostics: %q", toolOut[2])
	}
	if strings.Contains(toolOut[0], "<diagnostics>") {
		t.Fatalf("clean write reported diagnostics: %q", toolOut[0])
	}
}

func TestLSPToolRefusesPathsOutsideFolder(t *testing.T) {
	fakeLSPHome(t)
	e, _, _ := newEngine(t, Provider{BaseURL: "http://127.0.0.1:1", Style: tn.StyleOpenAI, Model: "fake", KeyValue: "k"})
	for _, tl := range e.Toolkit().Tools() {
		if tl.Name != "lsp" {
			continue
		}
		res, _ := tl.Execute(map[string]any{"operation": "hover", "file_path": "../x.fk", "line": 1.0, "character": 1.0}, nil)
		if !res.IsError || !strings.Contains(res.Output, "outside the folder") {
			t.Fatalf("got %+v", res)
		}
		return
	}
	t.Fatal("no lsp tool")
}

func TestLSPOffLeavesToolOut(t *testing.T) {
	t.Setenv("KARYA_LSP", "off")
	e, _, _ := newEngine(t, Provider{BaseURL: "http://127.0.0.1:1", Style: tn.StyleOpenAI, Model: "fake", KeyValue: "k"})
	for _, tl := range e.Toolkit().Tools() {
		if tl.Name == "lsp" {
			t.Fatal("lsp registered with KARYA_LSP=off")
		}
	}
}

func TestEditedPathsFromMetadata(t *testing.T) {
	ev := tn.AfterToolEvent{Result: tn.ToolResult{Metadata: map[string]any{"files": []any{
		map[string]any{"path": "a/b.go", "status": "modified"},
		map[string]any{"path": "gone.go", "status": "deleted"},
	}}}}
	got := editedPaths("/r", ev)
	if len(got) != 1 || got[0] != filepath.Join("/r", "a", "b.go") {
		t.Fatalf("%v", got)
	}
}
