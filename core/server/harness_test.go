package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

func TestParseHarness(t *testing.T) {
	cases := []struct {
		in   string
		want string
		bad  bool
	}{
		{"", HarnessStandard, false},
		{"standard", HarnessStandard, false},
		{"default", HarnessStandard, false},
		{"FREEHAND", HarnessFreehand, false},
		{"codemode", HarnessCodeMode, false},
		{"code-mode", HarnessCodeMode, false},
		{"code_mode", HarnessCodeMode, false},
		{"bogus", "", true},
	}
	for _, c := range cases {
		got, err := ParseHarness(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("ParseHarness(%q): expected error, got %q", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ParseHarness(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestHarnessResolutionPrecedence(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KARYA_HARNESS", "")

	e := &Toolnexus{root: dir}
	httpProv := Provider{Style: tn.StyleOpenAI, Model: "test-model"}
	acpProv := Provider{ACP: []string{"claude"}}

	// 1. Default is standard.
	if m, _ := e.harnessFor("s1", httpProv); m != HarnessStandard {
		t.Fatalf("default = %q, want standard", m)
	}

	// 2. Folder settings.json sets freehand.
	if err := os.MkdirAll(filepath.Join(dir, ".karya"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".karya", "settings.json"), []byte(`{"harness":"freehand","harness_runtime":"bun"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, why := e.harnessFor("s1", httpProv); m != HarnessFreehand || why != "settings.json" {
		t.Fatalf("settings.json = %q (%s), want freehand", m, why)
	}

	// 3. KARYA_HARNESS overrides settings.json.
	t.Setenv("KARYA_HARNESS", "codemode")
	if m, why := e.harnessFor("s1", httpProv); m != HarnessCodeMode || why != "KARYA_HARNESS" {
		t.Fatalf("env = %q (%s), want codemode", m, why)
	}

	// 4. Server flag overrides env.
	if err := e.SetDefaultHarness("freehand"); err != nil {
		t.Fatal(err)
	}
	if m, why := e.harnessFor("s1", httpProv); m != HarnessFreehand || why != "server --harness flag" {
		t.Fatalf("flag = %q (%s), want freehand", m, why)
	}

	// 5. Session override beats server flag.
	e.hr.override = map[string]string{"s1": HarnessStandard}
	if m, why := e.harnessFor("s1", httpProv); m != HarnessStandard || why != "session override" {
		t.Fatalf("session override = %q (%s), want standard", m, why)
	}

	// 6. ACP/exec providers always stay standard.
	if m, _ := e.harnessFor("s1", acpProv); m != HarnessStandard {
		t.Fatalf("acp provider = %q, want standard", m)
	}
}

// fakeHarnessLLM serves a 2-step OpenAI Chat Completions script:
// turn 1 returns a tool call (toolName, toolArgsJSON); turn 2 echoes the tool output.
func fakeHarnessLLM(t *testing.T, toolName, toolArgsJSON string, sawTools *[]string) *httptest.Server {
	t.Helper()
	var step atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		if sawTools != nil && len(*sawTools) == 0 {
			for _, td := range req.Tools {
				*sawTools = append(*sawTools, td.Function.Name)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		n := step.Add(1)
		if n == 1 && toolName != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-1", "object": "chat.completion", "model": "fake",
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{map[string]any{
							"id": "call_1", "type": "function",
							"function": map[string]any{"name": toolName, "arguments": toolArgsJSON},
						}},
					},
				}},
			})
			return
		}
		// Return the last tool output (or "ok-standard" if none).
		reply := "ok-standard"
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i]["role"] == "tool" {
				reply, _ = req.Messages[i]["content"].(string)
				break
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-2", "object": "chat.completion", "model": "fake",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "FINAL:" + strings.TrimSpace(reply)},
			}},
		})
	}))
}

func TestHarnessSmokeStandardFreehandCodeMode(t *testing.T) {
	t.Run("standard", func(t *testing.T) {
		var saw []string
		srv := fakeHarnessLLM(t, "", "", &saw)
		defer srv.Close()

		h, err := buildHarness(HarnessStandard, t.TempDir(), nil, false)
		if err != nil || h != nil {
			t.Fatalf("standard harness = %v, %v; want nil, nil", h, err)
		}
		tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
		if err != nil {
			t.Fatal(err)
		}
		tk.Register(tn.Tool{
			Name:        "ping",
			Description: "returns pong",
			InputSchema: tn.JSONSchema{"type": "object"},
			Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
				return tn.ToolResult{Output: "pong"}, nil
			},
		})
		c := tn.CreateClient(tn.ClientOptions{
			BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", APIKey: "k",
			Harness: h,
		})
		defer c.Close()
		res, err := c.Run(context.Background(), "hi", tk)
		if err != nil || !strings.Contains(res.Text, "FINAL:ok-standard") {
			t.Fatalf("standard run: text=%q err=%v", res.Text, err)
		}
	})

	t.Run("freehand", func(t *testing.T) {
		var saw []string
		srv := fakeHarnessLLM(t, "bash", `{"command":"echo freehand-ok"}`, &saw)
		defer srv.Close()

		var hookSawBash atomic.Bool
		hostHooks := &tn.Hooks{
			BeforeTool: func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if ev.Name == "bash" {
					hookSawBash.Store(true)
				}
				return nil, nil
			},
		}
		h, err := buildHarness(HarnessFreehand, t.TempDir(), nil, false)
		if err != nil || h == nil {
			t.Fatalf("freehand harness: %v %v", h, err)
		}
		tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
		if err != nil {
			t.Fatal(err)
		}
		c := tn.CreateClient(tn.ClientOptions{
			BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", APIKey: "k",
			Hooks: hostHooks, Harness: h,
		})
		defer c.Close()
		res, err := c.Run(context.Background(), "run echo", tk)
		if err != nil || !strings.Contains(res.Text, "FINAL:freehand-ok") {
			t.Fatalf("freehand run: text=%q err=%v", res.Text, err)
		}
		if !hookSawBash.Load() {
			t.Fatalf("expected host BeforeTool hook to observe freehand bash call; saw tools=%v", saw)
		}
	})

	t.Run("codemode", func(t *testing.T) {
		// CodeMode uses Karya's in-process clicodemode engine (no Node/Bun
		// subprocess required), so buildHarness returns (nil, nil) and
		// newClientWith enables sc.code = true.
		h, err := buildHarness(HarnessCodeMode, t.TempDir(), nil, false)
		if err != nil || h != nil {
			t.Fatalf("codemode buildHarness = %v, %v; want nil, nil (handled by Karya clicodemode)", h, err)
		}
	})
}

// query sends one query frame and returns its result frame.
func (c *client) query(name, session, arg string) wire.Frame {
	c.t.Helper()
	c.send(wire.Frame{Kind: wire.KindQuery, Query: name, Session: session, Text: arg})
	f := c.recv()
	if f.Kind != wire.KindResult {
		c.t.Fatalf("query %s %q: got %+v, want a result", name, arg, f)
	}
	return f
}

// TestQueryHarnessSwitchesOneSession drives /harness over the wire: status,
// a per-session switch, an unknown name, and reset.
func TestQueryHarnessSwitchesOneSession(t *testing.T) {
	t.Setenv("KARYA_HARNESS", "")
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	c := h.dial(t)

	if f := c.query("harness", "s1", ""); f.IsError || !strings.Contains(f.Output, "harness: standard (default)") ||
		!strings.Contains(f.Output, "available: standard, freehand, codemode") || strings.Contains(f.Output, "applies from") {
		t.Fatalf("status = %+v", f)
	}
	if f := c.query("harness", "s1", "freehand"); f.IsError || !strings.Contains(f.Output, "harness: freehand (session override)") ||
		!strings.Contains(f.Output, "applies from the next message") {
		t.Fatalf("switch to freehand = %+v", f)
	}
	if f := c.query("harness", "s2", ""); f.IsError || !strings.Contains(f.Output, "harness: standard (default)") {
		t.Fatalf("another session followed s1's switch: %+v", f)
	}
	if f := c.query("harness", "s1", "cli"); f.IsError || !strings.Contains(f.Output, "harness: codemode (session override)") ||
		!strings.Contains(f.Output, "in-process") {
		t.Fatalf("switch to codemode = %+v", f)
	}
	if f := c.query("harness", "s1", "bogus"); !f.IsError || !strings.Contains(f.Output+f.Error, "unknown harness") {
		t.Fatalf("unknown harness = %+v", f)
	}
	if f := c.query("harness", "s1", ""); !strings.Contains(f.Output, "harness: codemode") {
		t.Fatalf("a refused switch changed the session: %+v", f)
	}
	if f := c.query("harness", "s1", "reset"); f.IsError || !strings.Contains(f.Output, "harness: standard (default)") {
		t.Fatalf("reset = %+v", f)
	}
}

// TestQueriesWaitForEngineAtStartup: a query sent before the engine has
// started (a client that connects right after launch) waits for it instead of
// failing with "engine not ready".
func TestQueriesWaitForEngineAtStartup(t *testing.T) {
	t.Setenv("KARYA_HARNESS", "")
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	prov := fakeProvider(t, reply{texts: []string{"ok"}}, reply{}, &atomic.Bool{})
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: prov.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"},
		loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	hn := &harness{srv: s, addr: ln.Addr().String(), store: st, root: root}

	names := []string{"harness", "plan", "think", "threads", "tools", "cache", "codemode", "hooks", "personas", "agent_usage", "model", "max-turns", "context"}
	results := make(chan wire.Frame, len(names))
	for _, name := range names {
		c := hn.dial(t)
		go func() { results <- c.query(name, "s1", "") }()
	}
	time.Sleep(200 * time.Millisecond) // every query has reached the server
	s.SetEngine(eng, nil)
	for range names {
		if f := <-results; f.IsError {
			t.Errorf("query %q failed at startup: %s%s", f.Query, f.Output, f.Error)
		}
	}
}

// TestQueryHarnessBeforeTheSessionExists: the terminal sends /harness with no
// session id on a fresh start and after /clear (the next message creates the
// session). The choice must apply to that next session, not be lost.
func TestQueryHarnessBeforeTheSessionExists(t *testing.T) {
	t.Setenv("KARYA_HARNESS", "")
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	c := h.dial(t)

	if f := c.query("harness", "", "codemode"); f.IsError || !strings.Contains(f.Output, "harness: codemode") {
		t.Fatalf("switch with no session = %+v", f)
	}
	if f := c.query("harness", "new-session", ""); !strings.Contains(f.Output, "harness: codemode") {
		t.Fatalf("the next session did not get the harness chosen before it existed: %+v", f)
	}
	if f := c.query("harness", "", "reset"); f.IsError || !strings.Contains(f.Output, "harness: standard") {
		t.Fatalf("reset with no session = %+v", f)
	}
	if f := c.query("harness", "new-session", ""); !strings.Contains(f.Output, "harness: standard") {
		t.Fatalf("reset with no session did not clear the default: %+v", f)
	}
}

// TestFreehandToolSurface: what a freehand run offers the model, whatever
// else the session's toolkit holds.
func TestFreehandToolSurface(t *testing.T) {
	tool := func(name string, src tn.ToolSource) tn.Tool {
		return tn.Tool{Name: name, Source: src, Description: name, InputSchema: tn.JSONSchema{"type": "object"},
			Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) { return tn.ToolResult{}, nil }}
	}
	host := []tn.Tool{
		tool("bash", tn.SourceBuiltin), tool("read", tn.SourceBuiltin), tool("edit", tn.SourceBuiltin), tool("grep", tn.SourceBuiltin), tool("glob", tn.SourceBuiltin),
		tool("task", tn.SourceCustom), tool("thread_spawn", tn.SourceCustom), tool("memory_write", tn.SourceCustom), tool("skill", tn.SourceSkill),
		tool("write_plan", tn.SourceCustom), tool("exit_plan_mode", tn.SourceCustom),
		tool("list_mcp_resources", tn.SourceMCP), tool("read_mcp_resource", tn.SourceMCP),
	}
	cases := []struct {
		name  string
		extra []tn.Tool
		plan  bool
		want  []string
	}{
		{name: "plain", want: []string{"bash", "history"}},
		{name: "a connected MCP server", extra: []tn.Tool{tool("github_search", tn.SourceMCP)},
			want: []string{"bash", "github_search", "history", "list_mcp_resources", "read_mcp_resource"}},
		{name: "plan mode", plan: true, want: []string{"bash", "exit_plan_mode", "glob", "grep", "history", "read", "write_plan"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false})
			if err != nil {
				t.Fatal(err)
			}
			tk.Register(append(append([]tn.Tool{}, host...), c.extra...)...)
			h, err := buildHarness(HarnessFreehand, t.TempDir(), func() bool { return c.plan }, true)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tl := range h.Tools(tk).Tools() {
				got = append(got, tl.Name)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Fatalf("offered %v, want %v", got, c.want)
			}
			if len(tk.Tools()) != len(host)+len(c.extra) {
				t.Fatal("the session's own toolkit was changed")
			}
			if p := h.Prompt("the session prompt"); p != "the session prompt" {
				t.Fatalf("a session's composed prompt was changed: %q", p)
			}
		})
	}
	// A thread keeps its persona and gains the freehand text.
	h, _ := buildHarness(HarnessFreehand, t.TempDir(), nil, false)
	if p := h.Prompt("You review code."); !strings.HasPrefix(p, "You review code.") || !strings.Contains(p, "through bash") {
		t.Fatalf("thread prompt = %q", p)
	}
}

// The footer reads /codemode. With the codemode harness the model's tools
// are REPL and Poll, so it must not say "off".
func TestCodeModeStatusFollowsTheHarness(t *testing.T) {
	t.Setenv("KARYA_HARNESS", "")
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	c := h.dial(t)
	if f := c.query("codemode", "s1", ""); !strings.HasPrefix(f.Output, "code mode: off") {
		t.Fatalf("standard harness: %+v", f)
	}
	c.query("harness", "s1", "codemode")
	if f := c.query("codemode", "s1", ""); !strings.HasPrefix(f.Output, "code mode: on (the codemode harness") {
		t.Fatalf("codemode harness: %+v", f)
	}
	c.query("harness", "s1", "freehand")
	if f := c.query("codemode", "s1", ""); !strings.HasPrefix(f.Output, "code mode: off (the freehand harness") {
		t.Fatalf("freehand harness: %+v", f)
	}
}
