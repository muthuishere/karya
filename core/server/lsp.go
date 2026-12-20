package server

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/lsp"
)

// newLSP builds the language-server manager for the folder: gopls when it is
// installed, plus the servers declared under "lsp" in ~/.karya/karya.json.
// nil when KARYA_LSP=off or no server can run. Nothing starts here; a server
// starts on the first file of its language.
func newLSP(root string) *lsp.Manager {
	if os.Getenv("KARYA_LSP") == "off" {
		return nil
	}
	home, _ := os.UserHomeDir()
	cfg := lsp.LoadConfig(home, root)
	for _, w := range cfg.Warnings {
		log.Printf("karyad: %s", w)
	}
	m := lsp.NewManager(root, cfg)
	if !m.Available() {
		return nil
	}
	return m
}

// lspTool is the read-only code-navigation tool. It is deferred (see
// deferredTools), so its schema is only sent once tool_search loads it.
func lspTool(m *lsp.Manager) tn.Tool {
	ops := make([]any, len(lsp.Operations))
	for i, o := range lsp.Operations {
		ops[i] = o
	}
	return tn.Tool{
		Name: "lsp",
		Description: "Ask the language server about code: go_to_definition, find_references, hover (type and docs), " +
			"document_symbol (outline of a file), workspace_symbol (find a symbol by name), go_to_implementation, " +
			"prepare_call_hierarchy, incoming_calls (who calls this), outgoing_calls (what this calls). " +
			"line and character are 1-based, as an editor shows them. Go works out of the box (gopls); other languages need a server declared in ~/.karya/karya.json.",
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"operation": map[string]any{"type": "string", "enum": ops},
				"file_path": map[string]any{"type": "string", "description": "file in the folder (relative or absolute); for workspace_symbol it only picks the language"},
				"line":      map[string]any{"type": "integer", "description": "1-based line of the symbol"},
				"character": map[string]any{"type": "integer", "description": "1-based column of the symbol"},
				"query":     map[string]any{"type": "string", "description": "workspace_symbol: the name (or part) to search for"},
			},
			"required": []any{"operation"},
		},
		Source: tn.SourceCustom,
		Hints:  &tn.ToolHints{ReadOnly: true},
		Execute: func(a map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ctx := context.Background()
			if tc != nil && tc.Ctx != nil {
				ctx = tc.Ctx
			}
			q := lsp.Query{Operation: str2(a, "operation"), FilePath: str2(a, "file_path"),
				Line: intArg(a, "line"), Character: intArg(a, "character"), Query: str2(a, "query")}
			if q.FilePath != "" && !inside(m.Root(), q.FilePath) {
				return tn.ToolResult{IsError: true, Output: q.FilePath + ": outside the folder"}, nil
			}
			res, err := m.Do(ctx, q)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: err.Error()}, nil
			}
			return tn.ToolResult{Output: res.Result, Structured: res}, nil
		},
	}
}

// inside reports whether p (relative to root, or absolute) is in root.
func inside(root, p string) bool {
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	r, err := filepath.Rel(root, lsp.Canonical(p))
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

func intArg(a map[string]any, k string) int {
	switch v := a[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	}
	return 0
}

// lspDiagWait is how long an edit waits for a running server's fresh
// diagnostics (KARYA_LSP_DIAG_WAIT_MS, default 1500).
func lspDiagWait() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("KARYA_LSP_DIAG_WAIT_MS")); err == nil && v >= 0 {
		return time.Duration(v) * time.Millisecond
	}
	return 1500 * time.Millisecond
}

// lspAfterTool runs after every tool call of a parent session. A
// successful edit/write/apply_patch is synced to its language server
// (didChange + didSave), and when that server is already running the call
// waits briefly for the fresh diagnostics. Whatever the session has
// pending is appended to this result: toolnexus has no attachment
// channel yet (docs/toolnexus-requests/diagnostics-attachments.md), so the
// next tool result carries them. A cold server never delays an edit; its
// diagnostics ride on a later result.
func (e *Toolnexus) lspAfterTool(ctx context.Context, session string, ev tn.AfterToolEvent) string {
	if e.lsp == nil {
		return ""
	}
	if !ev.Result.IsError {
		var warm []string
		for _, p := range editedPaths(e.root, ev) {
			if e.lsp.Handles(p) && e.lsp.Edited(ctx, session, p) {
				warm = append(warm, p)
			}
		}
		if len(warm) > 0 {
			e.lsp.Wait(ctx, session, warm, lspDiagWait())
		}
	}
	sets := e.lsp.Drain(session)
	if len(sets) == 0 {
		return ""
	}
	return "\n\n" + lsp.FormatDiagnostics(e.lsp.Root(), sets, 20)
}

// editedPaths are the files a tool result says it changed: the
// metadata.files list toolnexus puts on edit, write and apply_patch
// results (paths relative to the folder). Deleted files are skipped.
func editedPaths(root string, ev tn.AfterToolEvent) []string {
	files, _ := ev.Result.Metadata["files"].([]any)
	var out []string
	for _, f := range files {
		m, _ := f.(map[string]any)
		p, _ := m["path"].(string)
		if st, _ := m["status"].(string); p == "" || st == "deleted" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, filepath.FromSlash(p))
		}
		out = append(out, p)
	}
	return out
}
