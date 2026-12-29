package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/lsp/lsptest"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/testhome"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// TestMain doubles as a fake ACP agent: run with KARYA_FAKE_ACP=1 it speaks
// just enough ACP (initialize, session/new, session/prompt) to answer
// "acp:<last user line>".
func TestMain(m *testing.M) {
	if os.Getenv("KARYA_FAKE_ACP") == "1" {
		fakeACP()
		os.Exit(0)
	}
	if os.Getenv("KARYA_FAKE_LSP") == "1" {
		lsptest.Serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
	if os.Getenv("KARYA_FAKE_EXEC") == "1" {
		fakeExec()
		os.Exit(0)
	}
	os.Setenv("KARYA_CROSSMEM", "off") // tests must not shell out to the user's crossmem
	os.Setenv("KARYA_LSP", "off")      // tests must not start the user's gopls; lsp tests turn it on
	done := testhome.Isolate()         // the usage ledger lives in HOME: never the user's own
	realHome = os.Getenv("HOME")       // the helpers give a test its own HOME while it is still this one
	rc := m.Run()
	done()
	os.Exit(rc)
}

func fakeACP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)
	out := json.NewEncoder(os.Stdout)
	var st fakeACPState
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Prompt []struct{ Text string } `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		if msg.ID == nil {
			if msg.Method == "session/cancel" {
				st.cancel(out)
			}
			continue
		}
		var result any = map[string]any{}
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1}
		case "session/new":
			result = map[string]any{"sessionId": "acp-1", "models": map[string]any{"currentModelId": "fast",
				"availableModels": []map[string]any{{"modelId": "fast", "name": "Fast"}, {"modelId": "smart", "name": "Smart"}}}}
		case "session/prompt":
			text := ""
			if len(msg.Params.Prompt) > 0 {
				text = msg.Params.Prompt[0].Text
			}
			_, last, _ := strings.Cut(text, "SUPERSEDES-ALL-PRIOR: ")
			if os.Getenv("KARYA_FAKE_ACP_EXIT") != "" { // the agent dies mid-turn
				os.Exit(1)
			}
			if os.Getenv("KARYA_FAKE_ACP_PERM") != "" { // ask to run a command, and say what was chosen
				out.Encode(map[string]any{"jsonrpc": "2.0", "id": 900, "method": "session/request_permission", "params": map[string]any{
					"sessionId": "acp-1", "toolCall": map[string]any{"title": "Run", "kind": "execute", "rawInput": map[string]any{"command": "ls"}},
					"options": []map[string]any{{"optionId": "yes-once", "kind": "allow_once"}, {"optionId": "no-once", "kind": "reject_once"}}}})
				in.Scan()
				var a struct {
					Result struct {
						Outcome struct {
							OptionID string `json:"optionId"`
						} `json:"outcome"`
					} `json:"result"`
				}
				json.Unmarshal(in.Bytes(), &a)
				last = "chose=" + a.Result.Outcome.OptionID
			}
			if st.prompt(out, msg.ID, text, last) {
				continue
			}
			if dir := os.Getenv("KARYA_FAKE_ACP_HOLD"); dir != "" { // a reply that takes until dir/acp exists
				_ = os.WriteFile(filepath.Join(dir, "acp-started"), nil, 0o600)
				for {
					if _, err := os.Stat(filepath.Join(dir, "acp")); err == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": "acp-1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "acp:" + last}}}})
			result = map[string]any{"stopReason": "end_turn"}
		}
		out.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	}
}

// fakeExec is an exec adapter: it echoes what it was given, asks before
// "acting" in default mode, and keeps a counter as its state.
func fakeExec() {
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	in.Scan()
	var t execTurn
	json.Unmarshal(in.Bytes(), &t)
	fmt.Println("noise that is not json")
	out.Encode(map[string]any{"type": "text", "text": fmt.Sprintf("model=%s mode=%s hist=%d state=%q ", t.Model, t.Mode, len(t.History), t.State)})
	if t.Mode == "default" {
		out.Encode(map[string]any{"type": "ask", "id": "q1", "question": "run it?", "options": []string{"yes", "no"}})
		in.Scan()
		var a execAnswer
		json.Unmarshal(in.Bytes(), &a)
		out.Encode(map[string]any{"type": "text", "text": "answer=" + a.Answer})
	}
	out.Encode(map[string]any{"type": "tool_call", "id": "t1", "name": "bash", "args": map[string]any{"command": "ls"}})
	out.Encode(map[string]any{"type": "tool_result", "id": "t1", "name": "bash", "output": "a.go"})
	out.Encode(map[string]any{"type": "usage", "input_tokens": 10, "output_tokens": 3})
	out.Encode(map[string]any{"type": "state", "state": t.State + "x"})
	out.Encode(map[string]any{"type": "done"})
}

// echoModel is an OpenAI-style endpoint that answers with the model it was asked for.
func echoModel(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		b, _ := json.Marshal("model:" + fmt.Sprint(body["model"]))
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\ndata: [DONE]\n\n", b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRegistryModelPerSessionAndACP(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-local-key")
	t.Setenv("HOME", t.TempDir()) // the models cache
	t.Setenv("PATH", t.TempDir()) // only the fake agents, not this machine's claude/codex/grok
	prov := echoModel(t)
	home, root := t.TempDir(), t.TempDir()
	exe, _ := os.Executable()
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{
		"one":{"baseURL":%q,"key":"env:FAKE_KEY"},
		"fakeacp":{"kind":"acp","command":[%q],"env":["KARYA_FAKE_ACP=1"],"defaultModel":"default"},
		"mine":{"kind":"exec","command":[%q],"env":["KARYA_FAKE_EXEC=1"]}}}`, prov.URL+"/v1", exe, exe)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.UseRegistry(reg, ""); err != nil || eng.Model() != "one/m1" { // "" = the config's model
		t.Fatal(err, eng.Model())
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	h := &harness{srv: s, addr: ln.Addr().String()}
	c := h.dial(t)

	turn := func(sess, prompt, mode string) (string, wire.Frame) {
		t.Helper()
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: prompt, Session: sess, Mode: mode})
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
	query := func(sess, q, arg string) wire.Frame {
		t.Helper()
		c.send(wire.Frame{Kind: wire.KindQuery, Query: q, Text: arg, Session: sess})
		for {
			if f := c.recv(); f.Kind == wire.KindResult {
				return f
			}
		}
	}

	text, done := turn("", "hi", ModeBypass)
	sess := done.Session
	if text != "model:m1" {
		t.Fatalf("default model turn = %q %+v", text, done)
	}
	if f := query(sess, "model", "one/m2"); f.IsError || !strings.Contains(f.Output, "one/m1 → one/m2") {
		t.Fatalf("switch = %+v", f)
	}
	if text, _ := turn(sess, "again", ModeBypass); text != "model:m2" {
		t.Fatalf("after switch = %q", text)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".karya", "session-models.json"))
	if !strings.Contains(string(b), "one/m2") {
		t.Fatalf("choice not saved: %s", b)
	}
	if f := query(sess, "models", "one"); f.IsError || !strings.Contains(f.Output, "▶ one/m2") || !strings.Contains(f.Output, "one/m1") {
		t.Fatalf("models = %q", f.Output)
	}
	if f := query(sess, "models", ""); f.IsError || !strings.Contains(f.Output, "fakeacp/smart") || !strings.Contains(f.Output, "one/m1") {
		t.Fatalf("all models = %q", f.Output)
	}
	if f := query(sess, "providers", ""); f.IsError || !strings.Contains(f.Output, "✓ one") || !strings.Contains(f.Output, "fakeacp") || strings.Contains(f.Output, "fake-local-key") {
		t.Fatalf("providers = %q", f.Output)
	}
	if f := query(sess, "model", "nope/x"); !f.IsError {
		t.Fatalf("unknown provider accepted: %+v", f)
	}

	// ACP: runs in both modes; the agent's own permission requests go through Karya.
	if f := query(sess, "model", "fakeacp"); f.IsError {
		t.Fatalf("switch to acp = %+v", f)
	}
	if text, done := turn(sess, "ask first", ""); text != "acp:ask first" || done.Status != wire.StatusOK {
		t.Fatalf("acp in default mode = %q %+v", text, done)
	}
	if text, done := turn(sess, "hello agent", ModeBypass); text != "acp:hello agent" {
		t.Fatalf("acp turn = %q %+v", text, done)
	}
	// exec adapter: streams, asks through Karya in default mode, keeps state.
	if f := query(sess, "model", "mine"); f.IsError {
		t.Fatalf("switch to exec = %+v", f)
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "do it", Session: sess})
	var got string
	var sawCall, sawUsage bool
	for {
		f := c.recv()
		got += f.Text
		sawCall = sawCall || f.Kind == wire.KindToolCall && f.Tool == "bash"
		sawUsage = sawUsage || f.Kind == wire.KindUsage && f.Usage.InputTokens == 10
		if f.Kind == wire.KindAsk {
			c.send(wire.Frame{Kind: wire.KindAnswer, Session: f.Session, Turn: f.Turn, ID: f.ID, Answer: "yes"})
		}
		if f.Kind == wire.KindDone {
			if f.Status != wire.StatusOK {
				t.Fatalf("exec turn: %+v", f)
			}
			break
		}
	}
	if !strings.Contains(got, "model=default mode=default hist=") || !strings.Contains(got, `state=""`) || !strings.HasSuffix(got, "answer=yes") || !sawCall || !sawUsage {
		t.Fatalf("exec turn text=%q call=%v usage=%v", got, sawCall, sawUsage)
	}
	if text, _ := turn(sess, "next", ModeBypass); !strings.Contains(text, `mode=bypass`) || !strings.Contains(text, `state="x"`) {
		t.Fatalf("second exec turn = %q", text)
	}
	// The exec session's transcript is plain messages an API model can continue.
	if f := query(sess, "model", "one/m1"); f.IsError {
		t.Fatalf("switch back = %+v", f)
	}
	if text, done := turn(sess, "back to api", ModeBypass); text != "model:m1" {
		t.Fatalf("api after exec = %q %+v", text, done)
	}

	// Another session still runs the default.
	if text, _ := turn("", "fresh", ModeBypass); text != "model:m1" {
		t.Fatalf("other session = %q", text)
	}
}

func TestDefaultModelContextFallback(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("OPENAI_API_KEY", "test-key")

	// Configure a custom model with explicit context, plus a cached model list
	// overriding one built-in model, and leave anthropic/claude-sonnet-5-5 with
	// neither config context nor cached context.
	cfgDir := filepath.Join(home, ".karya")
	if err := os.MkdirAll(filepath.Join(cfgDir, "cache", "models"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{
		"model": "anthropic/claude-sonnet-5-5",
		"provider": {
			"anthropic": {
				"models": {
					"claude-custom-ctx": {"context": 150000}
				}
			},
			"custom": {
				"baseURL": "http://127.0.0.1:9999/v1",
				"noKey": true,
				"models": {
					"unknown-local": {}
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(cfgDir, "karya.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Cached /models gives claude-sonnet-4-5 a 256000 window (should beat 200000 fallback)
	// and claude-custom-ctx a 300000 window (explicit config 150000 should still beat it).
	cachedJSON := `{"at":"2026-01-01T00:00:00Z","models":[{"id":"claude-sonnet-4-5","context":256000},{"id":"claude-custom-ctx","context":300000}]}`
	if err := os.WriteFile(filepath.Join(cfgDir, "cache", "models", "anthropic.json"), []byte(cachedJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	defer st.Close()
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}

	// 1. Default preset anthropic/claude-sonnet-5-5 has no config or cache -> fallback 1000000 (Claude 5).
	if got := eng.ContextWindowFor("s1"); got != 1_000_000 {
		t.Errorf("anthropic/claude-sonnet-5-5 ContextWindowFor = %d, want 1000000", got)
	}
	// 2. Cached /models window beats DefaultModelContext fallback.
	if _, err := eng.SetModel("s2", "anthropic/claude-sonnet-4-5"); err != nil {
		t.Fatal(err)
	}
	if got := eng.ContextWindowFor("s2"); got != 256000 {
		t.Errorf("anthropic/claude-sonnet-4-5 (cached 256000) ContextWindowFor = %d, want 256000", got)
	}
	// 3. Explicit config model.Context beats both cached and fallback.
	if _, err := eng.SetModel("s3", "anthropic/claude-custom-ctx"); err != nil {
		t.Fatal(err)
	}
	if got := eng.ContextWindowFor("s3"); got != 150000 {
		t.Errorf("anthropic/claude-custom-ctx (config 150000) ContextWindowFor = %d, want 150000", got)
	}
	// 4. Unknown model still returns 0.
	if _, err := eng.SetModel("s4", "custom/unknown-local"); err != nil {
		t.Fatal(err)
	}
	if got := eng.ContextWindowFor("s4"); got != 0 {
		t.Errorf("custom/unknown-local ContextWindowFor = %d, want 0", got)
	}
}
