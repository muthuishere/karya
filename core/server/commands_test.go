package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/commands"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// withCommands points ~/.karya at a temp home and writes project commands
// (name -> file content) under the harness root.
func withCommands(t *testing.T, files map[string]string) func(*Server) {
	home := t.TempDir()
	old := commandHome
	commandHome = func() string { return home }
	t.Cleanup(func() { commandHome = old })
	return func(s *Server) {
		root := s.Root
		for name, text := range files {
			p := filepath.Join(root, ".karya", "commands", filepath.FromSlash(name)+".md")
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// startCmd is start() with the server's Root set and commands written.
func startCmd(t *testing.T, first, after reply, files map[string]string) *harness {
	t.Helper()
	var h *harness
	setRoot := func(s *Server) { s.Root = t.TempDir() }
	h = start(t, first, after, setRoot, withCommands(t, files))
	h.root = h.srv.Root
	return h
}

// userText is the newest user message stored for session.
func userText(t *testing.T, h *harness, session string) string {
	t.Helper()
	msgs, err := h.store.Get(session)
	if err != nil {
		t.Fatal(err)
	}
	var last string
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] == "user" {
			if s, ok := mm["content"].(string); ok {
				last = s
			} else {
				b, _ := json.Marshal(mm["content"])
				last = string(b)
			}
		}
	}
	return last
}

func TestCommandExpandsServerSide(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{}, map[string]string{
		"greet":  "---\ndescription: say hi\nargument-names: [who]\n---\nSay hello to $who, warmly.",
		"git/pr": "Summarise PR",
	})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/greet Bob", Mode: ModeBypass})
	frames := c.until(wire.KindDone)
	done := frames[len(frames)-1]
	if done.Status != wire.StatusOK {
		t.Fatalf("done %+v", done)
	}
	for _, f := range frames {
		if f.Kind == wire.KindQueued && f.Text != "/greet Bob" {
			t.Fatalf("queued frame must carry the typed line: %q", f.Text)
		}
	}
	if got := userText(t, h, done.Session); got != "Say hello to Bob, warmly." {
		t.Fatalf("model got %q", got)
	}
	// Namespaced, with args appended when the body uses no placeholder.
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/git:pr 42", Session: done.Session, Mode: ModeBypass})
	c.until(wire.KindDone)
	if got := userText(t, h, done.Session); got != "Summarise PR\n\n42" {
		t.Fatalf("model got %q", got)
	}
	// The escape, an unknown name and a path are sent as they are.
	for in, want := range map[string]string{"//greet Bob": "/greet Bob", "/nope x": "/nope x", "/etc/hosts?": "/etc/hosts?",
		"// note": "// note", "//host/path": "//host/path"} {
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: in, Session: done.Session, Mode: ModeBypass})
		c.until(wire.KindDone)
		if got := userText(t, h, done.Session); got != want {
			t.Fatalf("%q reached the model as %q, want %q", in, got, want)
		}
	}
}

func TestCommandInjectNeverExpands(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{}, map[string]string{"greet": "EXPANDED"})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi", Mode: ModeBypass})
	done := c.until(wire.KindDone)
	sess := done[len(done)-1].Session
	no, err := h.srv.Inject(sess, "/greet from a watch", ModeBypass)
	if err != nil {
		t.Fatal(err)
	}
	for f := c.recv(); f.Kind != wire.KindDone || f.Turn != no; f = c.recv() {
	}
	if got := userText(t, h, sess); got != "/greet from a watch" {
		t.Fatalf("injected prompt was expanded: %q", got)
	}
}

func TestCommandBudgetRejects(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{}, map[string]string{"big": "x $ARGUMENTS"})
	c := h.dial(t)
	seq := c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/big " + strings.Repeat("a", commands.MaxExpanded)})
	f := c.recv()
	if f.Kind != wire.KindDone || f.Status != wire.StatusRejected || f.ReplyTo != seq || !strings.Contains(f.Error, "limit is 4000000") {
		t.Fatalf("want rejected with the budget error, got %+v", f)
	}
}

func TestCommandModelOnlyRefusedForUser(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{}, map[string]string{"auto": "---\nuser-invocable: false\n---\nbody"})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/auto"})
	if f := c.recv(); f.Status != wire.StatusRejected || !strings.Contains(f.Error, "user-invocable") {
		t.Fatalf("got %+v", f)
	}
}

// narrowedResult runs one submit and returns its first tool result.
func narrowedResult(t *testing.T, c *client, f wire.Frame) wire.Frame {
	t.Helper()
	c.send(f)
	for _, fr := range c.until(wire.KindDone) {
		if fr.Kind == wire.KindToolResult {
			return fr
		}
	}
	t.Fatal("no tool result")
	return wire.Frame{}
}

func TestCommandNarrowsToolsEvenInBypass(t *testing.T) {
	files := map[string]string{"look": "---\nallowed-tools: Read, Bash(git *)\n---\nLook around"}
	h := startCmd(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"done"}}, files)
	c := h.dial(t)
	r := narrowedResult(t, c, wire.Frame{Kind: wire.KindSubmit, Prompt: "/look", Mode: ModeBypass})
	if !r.IsError || !strings.Contains(r.Output, "Not allowed: /look limits this turn to read, bash(git *)") {
		t.Fatalf("bash outside the rules ran: %+v", r)
	}
	// The same call on an ordinary turn runs: narrowing is per turn.
	r = narrowedResult(t, c, wire.Frame{Kind: wire.KindSubmit, Prompt: "plain", Session: r.Session, Mode: ModeBypass})
	if r.IsError {
		t.Fatalf("ordinary turn narrowed: %+v", r)
	}
}

func TestCommandNarrowsCallTool(t *testing.T) {
	files := map[string]string{"look": "---\nallowed-tools: [Read]\n---\nLook"}
	args := `{"name":"bash","arguments":{"command":"echo hi"}}`
	h := startCmd(t, reply{tool: "call_tool", args: args}, reply{texts: []string{"done"}}, files)
	c := h.dial(t)
	r := narrowedResult(t, c, wire.Frame{Kind: wire.KindSubmit, Prompt: "/look", Mode: ModeBypass})
	if !r.IsError || !strings.Contains(r.Output, "Not allowed") {
		t.Fatalf("call_tool bash ran: %+v", r)
	}
}

func TestCommandNarrowingSurvivesTheQueue(t *testing.T) {
	files := map[string]string{"look": "---\nallowed-tools: Read\n---\nLook"}
	// Every turn calls bash; the continuation is slow, holding turn 1 open.
	h := startCmd(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"ok"}, delay: 500 * time.Millisecond}, files)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "one", Mode: ModeBypass})
	first := c.recv()
	for first.Kind != wire.KindToolCall {
		first = c.recv()
	}
	seq := c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/look", Session: first.Session, Mode: ModeBypass})
	results := map[int64]wire.Frame{}
	var queued int64
	dones := 0
	for dones < 2 {
		f := c.recv()
		switch f.Kind {
		case wire.KindQueued:
			if f.ReplyTo == seq && f.Position > 0 {
				queued = f.Turn
			}
		case wire.KindToolResult:
			results[f.Turn] = f
		case wire.KindDone:
			dones++
		}
	}
	if queued == 0 || results[first.Turn].IsError || !results[queued].IsError {
		t.Fatalf("queued=%d first=%+v queuedResult=%+v", queued, results[first.Turn], results[queued])
	}
}

func TestQueryCommandsJSON(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{}, map[string]string{
		"a":   "---\ndescription: first\nargument-hint: <x>\n---\nbody",
		"bad": "---\ndescription: [\n---\nbody",
	})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindQuery, Query: "commands"})
	f := c.recv()
	var set commands.Set
	if f.Kind != wire.KindResult || f.IsError || json.Unmarshal([]byte(f.Output), &set) != nil {
		t.Fatalf("result %+v", f)
	}
	if len(set.Commands) != 1 || set.Commands[0].Name != "a" || set.Commands[0].ArgumentHint != "<x>" || set.Commands[0].Scope != "project" || len(set.Problems) != 1 {
		t.Fatalf("set %+v", set)
	}
	if strings.Contains(f.Output, `"body"`) {
		t.Fatalf("the body must not go over the wire: %s", f.Output)
	}
}

func TestSlashCommandToolHonoursDisableModelInvocation(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	old := commandHome
	commandHome = func() string { return home }
	t.Cleanup(func() { commandHome = old })
	dir := filepath.Join(root, ".karya", "commands")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "free.md"), []byte("---\nwhen_to_use: always\n---\nDo $1"), 0o644)
	os.WriteFile(filepath.Join(dir, "mine.md"), []byte("---\ndisable-model-invocation: true\n---\nSecret"), 0o644)
	e := &Toolnexus{root: root}
	if !e.hasModelCommands() {
		t.Fatal("free is model-invocable")
	}
	tool := e.commandTool()
	r, _ := tool.Execute(map[string]any{"name": "free", "arguments": "it"}, nil)
	if r.IsError || r.Output != "Do it" {
		t.Fatalf("free: %+v", r)
	}
	r, _ = tool.Execute(map[string]any{"name": "mine"}, nil)
	if !r.IsError || !strings.Contains(r.Output, "reserved for the user") {
		t.Fatalf("mine: %+v", r)
	}
	r, _ = tool.Execute(map[string]any{}, nil)
	if strings.Contains(r.Output, "/mine") || !strings.Contains(r.Output, "/free") {
		t.Fatalf("list: %q", r.Output)
	}
}

func TestCommandModelOverrideOneTurn(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-local-key")
	t.Setenv("HOME", t.TempDir())
	prov := echoModel(t)
	home, root := t.TempDir(), t.TempDir()
	exe, _ := os.Executable()
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{
		"one":{"baseURL":%q,"key":"env:FAKE_KEY"},
		"fakeacp":{"kind":"acp","command":[%q],"env":["KARYA_FAKE_ACP=1"],"defaultModel":"default"}}}`, prov.URL+"/v1", exe)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	old := commandHome
	commandHome = func() string { return home }
	t.Cleanup(func() { commandHome = old })
	dir := filepath.Join(root, ".karya", "commands")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "fast.md"), []byte("---\nmodel: one/m2\n---\nquick"), 0o644)
	os.WriteFile(filepath.Join(dir, "same.md"), []byte("---\nmodel: inherit\n---\nsame"), 0o644)
	os.WriteFile(filepath.Join(dir, "bogus.md"), []byte("---\nmodel: nope/x\n---\nx"), 0o644)
	os.WriteFile(filepath.Join(dir, "agent.md"), []byte("---\nmodel: fakeacp\n---\nx"), 0o644)

	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.Root = root
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	c := (&harness{srv: s, addr: ln.Addr().String()}).dial(t)
	turn := func(sess, prompt string) (string, wire.Frame) {
		t.Helper()
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: prompt, Session: sess, Mode: ModeBypass})
		var text string
		var done wire.Frame
		for _, f := range c.until(wire.KindDone) {
			if f.Kind == wire.KindText {
				text += f.Text
			}
			done = f
		}
		return text, done
	}
	text, done := turn("", "hi")
	sess := done.Session
	if text != "model:m1" {
		t.Fatalf("default = %q", text)
	}
	if text, _ := turn(sess, "/fast"); text != "model:m2" {
		t.Fatalf("command model = %q", text)
	}
	if text, _ := turn(sess, "after"); text != "model:m1" {
		t.Fatalf("the override must last one turn: %q", text)
	}
	if text, _ := turn(sess, "/same"); text != "model:m1" {
		t.Fatalf("inherit = %q", text)
	}
	if _, done := turn(sess, "/bogus"); done.Status != wire.StatusError || !strings.Contains(done.Error, `/bogus: model "nope/x"`) {
		t.Fatalf("unknown model: %+v", done)
	}
	if _, done := turn(sess, "/agent"); done.Status != wire.StatusError || !strings.Contains(done.Error, "ACP agent") {
		t.Fatalf("acp model: %+v", done)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".karya", "session-models.json")); strings.Contains(string(b), "m2") {
		t.Fatalf("a command's model must not stick to the session: %s", b)
	}
}

func TestCommandNarrowsSubAgents(t *testing.T) {
	ct := &CommandTurn{Name: "look", Rules: []commands.Rule{{Tool: "read"}}}
	ti := &turnInfo{h: TurnHooks{Mode: ModeBypass, Command: ct}, gate: narrow(ct, nil)}
	e := &Toolnexus{}
	o := e.childOptions(&tn.ToolContext{Ctx: context.WithValue(context.Background(), turnKey{}, ti), CallID: "task-1"})
	ov, err := o.Hooks.BeforeTool(context.Background(), tn.BeforeToolEvent{ID: "c1", Name: "bash", Args: map[string]any{"command": "echo hi"}})
	if err != nil || ov == nil || ov.Result == nil || !ov.Result.IsError || !strings.Contains(ov.Result.Output, "Not allowed: /look") {
		t.Fatalf("a sub-agent's bash ran under /look: %+v %v", ov, err)
	}
	ov, err = o.Hooks.BeforeTool(context.Background(), tn.BeforeToolEvent{ID: "c2", Name: "read", Args: map[string]any{"file_path": "x"}})
	if err != nil || ov != nil {
		t.Fatalf("read refused: %+v %v", ov, err)
	}
}
