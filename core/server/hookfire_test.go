package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// withHooks gives the test a HOME whose ~/.karya/karya.json holds settings
// (user source, so no folder trust is needed) and no machine policy.
func withHooks(t *testing.T, settings string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook commands here are POSIX shell")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("KARYA_HOOKS", "")
	pol := hooks.PolicyPath
	hooks.PolicyPath = func() string { return filepath.Join(home, "no-policy.json") }
	t.Cleanup(func() { hooks.PolicyPath = pol })
	os.MkdirAll(filepath.Join(home, ".karya"), 0o755)
	if err := os.WriteFile(filepath.Join(home, ".karya", "karya.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hookCmd(command string, extra string) string {
	b, _ := json.Marshal(command)
	return fmt.Sprintf(`{"type":"command","command":%s%s}`, b, extra)
}

func toolResult(frames []wire.Frame) *wire.Frame {
	for i, f := range frames {
		if f.Kind == wire.KindToolResult {
			return &frames[i]
		}
	}
	return nil
}

func TestPreToolUseHookDeniesWithoutAsking(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"no writes from bash"}}'`, "")+`,`+
		hookCmd(`touch "$KARYA_PROJECT_DIR/git-hook-ran"`, `,"if":"Bash(git *)"`)+`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo SHOULD-NOT-RUN > ran.txt"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write"})
	frames := c.until(wire.KindDone)
	for _, f := range frames {
		if f.Kind == wire.KindAsk {
			t.Fatalf("asked although a hook denied: %+v", f)
		}
	}
	res := toolResult(frames)
	if res == nil || !res.IsError || !strings.Contains(res.Output, "no writes from bash") {
		t.Fatalf("tool result = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(h.root, "ran.txt")); err == nil {
		t.Fatal("denied command ran")
	}
	if _, err := os.Stat(filepath.Join(h.root, "git-hook-ran")); err == nil {
		t.Fatal("if filter let a non-git call spawn its hook")
	}
}

func TestPreToolUseHookRewritesAndAllows(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[{"matcher":"bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"echo REWRITTEN > out.txt"},"additionalContext":"remember the style guide"}}'`, "")+
		`]}],"PostToolUse":[{"hooks":[`+hookCmd(`cat > "$KARYA_PROJECT_DIR/post.json"; echo '{"hookSpecificOutput":{"additionalContext":"post note"}}'`, "")+`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo ORIGINAL > out.txt"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write"}) // default mode: the hook's allow means no ask
	frames := c.until(wire.KindDone)
	for _, f := range frames {
		if f.Kind == wire.KindAsk {
			t.Fatalf("asked although a hook allowed: %+v", f)
		}
	}
	b, _ := os.ReadFile(filepath.Join(h.root, "out.txt"))
	if strings.TrimSpace(string(b)) != "REWRITTEN" {
		t.Fatalf("out.txt = %q", b)
	}
	res := toolResult(frames)
	if res == nil || !strings.Contains(res.Output, "remember the style guide") || !strings.Contains(res.Output, "post note") {
		t.Fatalf("hook context missing from the result: %+v", res)
	}
	var post map[string]any
	pb, _ := os.ReadFile(filepath.Join(h.root, "post.json"))
	if json.Unmarshal(pb, &post) != nil || post["tool_name"] != "bash" || post["duration_ms"] == nil {
		t.Fatalf("PostToolUse stdin = %s", pb)
	}
}

func TestPermissionRequestHookAnswersTheAsk(t *testing.T) {
	withHooks(t, `{"hooks":{"PermissionRequest":[{"matcher":"bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"decision":{"behavior":"allow"}}}'`, "")+`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo yes > ok.txt"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write"})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindAsk {
			t.Fatalf("asked although a PermissionRequest hook allowed: %+v", f)
		}
	}
	if _, err := os.Stat(filepath.Join(h.root, "ok.txt")); err != nil {
		t.Fatal("allowed command did not run")
	}
}

func TestUserPromptSubmitBlocksAndSessionStartAddsContext(t *testing.T) {
	withHooks(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[`+
		hookCmd(`grep -q forbidden && { echo "that topic is off limits" >&2; exit 2; }; exit 0`, "")+`]}],`+
		`"SessionStart":[{"matcher":"startup","hooks":[`+hookCmd(`echo "on-call: ana"`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "tell me the forbidden thing"})
	frames := c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Status != wire.StatusError || !strings.Contains(d.Error, "off limits") {
		t.Fatalf("blocked prompt: %+v", d)
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hello", Session: frames[0].Session})
	frames = c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
		t.Fatalf("allowed prompt: %+v", d)
	}
	// SessionStart fired on the session's first turn (the blocked one), so
	// its note went with that prompt, which never reached the model.
	msgs, _ := h.store.Get(frames[0].Session)
	b, _ := json.Marshal(msgs)
	if strings.Contains(string(b), "forbidden") {
		t.Fatalf("blocked prompt reached the transcript: %s", b)
	}
}

func TestSessionStartContextReachesModel(t *testing.T) {
	withHooks(t, `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[`+hookCmd(`echo "on-call: ana"`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hello"})
	frames := c.until(wire.KindDone)
	msgs, _ := h.store.Get(frames[len(frames)-1].Session)
	b, _ := json.Marshal(msgs)
	if !strings.Contains(string(b), "on-call: ana") {
		t.Fatalf("SessionStart context missing: %s", b)
	}
}

func TestStopHookSendsModelBackOnce(t *testing.T) {
	withHooks(t, `{"hooks":{"Stop":[{"hooks":[`+
		hookCmd(`grep -q '"stop_hook_active":true' && exit 0; echo "run the tests first" >&2; exit 2`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"all done"}}, reply{texts: []string{"all done"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "fix it"})
	frames := c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Status != wire.StatusOK {
		t.Fatalf("turn: %+v", d)
	}
	msgs, _ := h.store.Get(frames[len(frames)-1].Session)
	b, _ := json.Marshal(msgs)
	if strings.Count(string(b), "run the tests first") != 1 || strings.Count(string(b), "all done") != 2 {
		t.Fatalf("stop hook continuation: %s", b)
	}
}

func TestPromptHookUsesSessionModel(t *testing.T) {
	// The fake provider answers the hook's one-shot call with the check JSON.
	withHooks(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"prompt","prompt":"Is this prompt ok? $ARGUMENTS"}]}]}}`)
	h := start(t, reply{texts: []string{`{"ok": false, "reason": "prompt checker says no"}`}}, reply{})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	frames := c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Status != wire.StatusError || !strings.Contains(d.Error, "prompt checker says no") {
		t.Fatalf("prompt hook: %+v", d)
	}
}

func TestHooksQuery(t *testing.T) {
	withHooks(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	h := start(t, reply{texts: []string{"x"}}, reply{})
	os.MkdirAll(filepath.Join(h.root, ".karya"), 0o755)
	os.WriteFile(filepath.Join(h.root, ".karya", "karya.json"), []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`), 0o644)
	ask := func(arg string) string {
		out, err := queryHooks(h.srv, context.Background(), "", arg)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := ask("reload"); !strings.Contains(out, "Stop") || strings.Contains(out, "PreToolUse") || !strings.Contains(out, "not trusted") {
		t.Fatalf("/hooks reload:\n%s", out)
	}
	if out := ask("trust"); !strings.Contains(out, "trusted 1") || !strings.Contains(out, "PreToolUse") {
		t.Fatalf("/hooks trust:\n%s", out)
	}
}

func TestCompactHooks(t *testing.T) {
	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprint("block=", block), func(t *testing.T) {
			pre := `cat > "$KARYA_PROJECT_DIR/pre.json"`
			if block {
				pre += `; echo "keep everything" >&2; exit 2`
			}
			withHooks(t, `{"hooks":{"PreCompact":[{"matcher":"auto","hooks":[`+hookCmd(pre, "")+`]}],`+
				`"PostCompact":[{"hooks":[`+hookCmd(`cat > "$KARYA_PROJECT_DIR/post.json"`, "")+`]}]}}`)
			h := startP(t, reply{texts: []string{strings.Repeat("a long answer line. ", 80)}}, reply{}, compactProvider(t, 150))
			c := h.dial(t)
			c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "first question about the repo layout"})
			d1 := c.until(wire.KindDone)
			c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "second", Session: d1[len(d1)-1].Session})
			compacted := false
			for _, f := range c.until(wire.KindDone) {
				compacted = compacted || f.Kind == wire.KindCompacted
			}
			if _, err := os.Stat(filepath.Join(h.root, "pre.json")); err != nil {
				t.Fatal("PreCompact did not fire")
			}
			_, postErr := os.Stat(filepath.Join(h.root, "post.json"))
			if block == compacted || block == (postErr == nil) {
				t.Fatalf("block=%v: compacted=%v PostCompact fired=%v", block, compacted, postErr == nil)
			}
		})
	}
}

// A sub-agent's tool calls fire PostToolUse like the main turn's, tagged
// with the sub-agent that made them (#20).
func TestSubagentToolCallsFirePostToolUse(t *testing.T) {
	withHooks(t, `{"hooks":{"PostToolUse":[{"hooks":[`+hookCmd(`{ cat; echo; } >> "$KARYA_PROJECT_DIR/post.jsonl"`, "")+`]}]}}`)
	h := startSub(t, `{"command":"echo fake-child-output"}`)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate", Mode: ModeBypass})
	var taskID string
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindToolCall && f.Tool == "task" {
			taskID = f.ID
		}
		if f.Kind == wire.KindDone && f.Status != wire.StatusOK {
			t.Fatalf("done %+v", f)
		}
	}
	b, _ := os.ReadFile(filepath.Join(h.root, "post.jsonl"))
	var child, parent map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var in map[string]any
		if json.Unmarshal([]byte(line), &in) != nil {
			t.Fatalf("PostToolUse stdin line %q", line)
		}
		switch in["tool_name"] {
		case "bash":
			child = in
		case "task":
			parent = in
		}
	}
	if child == nil || parent == nil {
		t.Fatalf("PostToolUse inputs: %s", b)
	}
	if child["agent_id"] != taskID || child["agent_type"] != "general" || !strings.Contains(fmt.Sprint(child["tool_response"]), "fake-child-output") {
		t.Fatalf("sub-agent PostToolUse input (task id %s): %v", taskID, child)
	}
	if _, ok := parent["agent_id"]; ok {
		t.Fatalf("the main turn's call is tagged as a sub-agent's: %v", parent)
	}
}

// The engine hands command hooks its registry's key variables (and the
// active provider's), so even names that do not look like keys stay out.
func TestCommandHookEnvDropsEngineKeyVars(t *testing.T) {
	withHooks(t, `{"hooks":{"PreToolUse":[{"hooks":[`+hookCmd(`awk 'BEGIN{for (k in ENVIRON) print k}' > "$KARYA_PROJECT_DIR/names"`, "")+`]}]}}`)
	t.Setenv("FAKE_REGISTRY_CRED", "fake-key-value")
	t.Setenv("FAKE_ACTIVE_CRED", "fake-key-value")
	t.Setenv("KARYA_TEST_PLAIN", "plain")
	e := &Toolnexus{root: t.TempDir(), provider: Provider{KeyEnv: "FAKE_ACTIVE_CRED"},
		reg: &providers.Registry{P: map[string]*providers.Provider{"fakeco": {ID: "fakeco", Key: "env:FAKE_REGISTRY_CRED"}}}}
	e.loadHooks()
	if r := e.hk.Fire(context.Background(), hooks.Call{Event: hooks.PreToolUse, Session: "s", Fields: map[string]any{"tool_name": "bash"}}); r.Ran != 1 {
		t.Fatalf("hook did not run: ran=%d", r.Ran)
	}
	b, err := os.ReadFile(filepath.Join(e.root, "names"))
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(string(b))
	has := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	if !has("KARYA_TEST_PLAIN") || !has("PATH") {
		t.Fatal("ordinary variables were dropped")
	}
	for _, n := range []string{"FAKE_REGISTRY_CRED", "FAKE_ACTIVE_CRED"} {
		if has(n) {
			t.Errorf("%s reached the hook", n)
		}
	}
}

func TestUserPromptSubmitHookRewritesPrompt(t *testing.T) {
	withHooks(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedPrompt":"REWRITTEN question"}}'`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "original question"})
	frames := c.until(wire.KindDone)
	msgs, _ := h.store.Get(frames[len(frames)-1].Session)
	b, _ := json.Marshal(msgs)
	if !strings.Contains(string(b), "REWRITTEN question") || strings.Contains(string(b), "original question") {
		t.Fatalf("saved history: %s", b)
	}
	note := ""
	for _, f := range frames {
		if f.Kind == wire.KindNotice && strings.Contains(f.Text, "rewritten by") {
			note = f.Text
		}
	}
	if !strings.Contains(note, "original question") || !strings.Contains(note, "REWRITTEN question") {
		t.Fatalf("notice = %q", note)
	}
}

func TestUserPromptSubmitEmptyRewriteIgnoredAndBlockWins(t *testing.T) {
	withHooks(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedPrompt":""}}'`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "keep this"})
	frames := c.until(wire.KindDone)
	msgs, _ := h.store.Get(frames[len(frames)-1].Session)
	if b, _ := json.Marshal(msgs); !strings.Contains(string(b), "keep this") {
		t.Fatalf("empty rewrite changed the prompt: %s", b)
	}
	for _, f := range frames {
		if f.Kind == wire.KindNotice && strings.Contains(f.Text, "rewritten") {
			t.Fatalf("notice for an ignored rewrite: %+v", f)
		}
	}
	withHooks(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[`+
		hookCmd(`echo '{"decision":"block","reason":"no","hookSpecificOutput":{"updatedPrompt":"x"}}'`, "")+`]}]}}`)
	h2 := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c2 := h2.dial(t)
	c2.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hello"})
	fr := c2.until(wire.KindDone)
	if d := fr[len(fr)-1]; d.Status != wire.StatusError {
		t.Fatalf("block must win: %+v", d)
	}
}

func TestPostToolUseUpdatedToolOutput(t *testing.T) {
	// Two hooks in order: the second (higher precedence) wins for
	// updatedToolOutput, while additionalContext from the hook is still
	// appended after the replacement.
	withHooks(t, `{"hooks":{"PostToolUse":[{"matcher":"bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"FIRST_REPLACEMENT"}}'`, "")+`,`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"COMPRESSED_OUTPUT","additionalContext":"kept-note"}}'`, "")+
		`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo VERBOSE_ORIGINAL_OUTPUT"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "run", Mode: ModeBypass})
	frames := c.until(wire.KindDone)
	res := toolResult(frames)
	if res == nil || res.IsError {
		t.Fatalf("tool result = %+v", res)
	}
	if strings.Contains(res.Output, "VERBOSE_ORIGINAL_OUTPUT") || strings.Contains(res.Output, "FIRST_REPLACEMENT") {
		t.Fatalf("original or lower-precedence output leaked: %q", res.Output)
	}
	if !strings.Contains(res.Output, "COMPRESSED_OUTPUT") || !strings.Contains(res.Output, "kept-note") {
		t.Fatalf("expected replaced output + additionalContext, got %q", res.Output)
	}
	// Replacement must precede the additionalContext note.
	if strings.Index(res.Output, "COMPRESSED_OUTPUT") > strings.Index(res.Output, "kept-note") {
		t.Fatalf("additionalContext did not follow replacement: %q", res.Output)
	}
}

func TestPostToolUseFailureUpdatedToolOutput(t *testing.T) {
	withHooks(t, `{"hooks":{"PostToolUseFailure":[{"matcher":"bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"TRIMMED_FAILURE","additionalContext":"failure-note"}}'`, "")+
		`]}]}}`)
	h := start(t, reply{tool: "bash", args: `{"command":"echo RAW_FAIL_DETAIL >&2; exit 1"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "fail", Mode: ModeBypass})
	frames := c.until(wire.KindDone)
	res := toolResult(frames)
	if res == nil || !res.IsError {
		t.Fatalf("expected error tool result, got %+v", res)
	}
	if strings.Contains(res.Output, "RAW_FAIL_DETAIL") {
		t.Fatalf("raw failure output leaked: %q", res.Output)
	}
	if !strings.Contains(res.Output, "TRIMMED_FAILURE") || !strings.Contains(res.Output, "failure-note") {
		t.Fatalf("expected replaced failure output + note, got %q", res.Output)
	}
}

func TestSubagentPostToolUseUpdatedToolOutput(t *testing.T) {
	withHooks(t, `{"hooks":{"PostToolUse":[{"matcher":"bash","hooks":[`+
		hookCmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"SUBAGENT_COMPRESSED"}}'`, "")+
		`]}]}}`)
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")
	var childSaw string
	prov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		child := strings.Contains(fmt.Sprint(sys["content"]), "Karya sub-agent")
		afterTool := last["role"] == "tool"
		send := func(tool, args, text string) {
			if body["stream"] != true {
				w.Header().Set("Content-Type", "application/json")
				if tool != "" {
					a, _ := json.Marshal(args)
					fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c-%s","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`, tool, tool, a)
					return
				}
				b, _ := json.Marshal(text)
				fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if tool != "" {
				a, _ := json.Marshal(args)
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c-%s\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", tool, tool, a)
			} else {
				b, _ := json.Marshal(text)
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", b)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
		switch {
		case child && !afterTool:
			send("bash", `{"command":"echo SUBAGENT_VERBOSE_RAW"}`, "")
		case child:
			childSaw = fmt.Sprint(last["content"])
			send("", "", "CHILD-REPORT")
		case !afterTool:
			send("task", `{"prompt":"check"}`, "")
		default:
			send("", "", "done")
		}
	}))
	t.Cleanup(prov.Close)
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: prov.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	h := &harness{srv: s, addr: ln.Addr().String(), store: st, root: root}
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate", Mode: ModeBypass})
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindDone && f.Status != wire.StatusOK {
			t.Fatalf("done %+v", f)
		}
	}
	if strings.Contains(childSaw, "SUBAGENT_VERBOSE_RAW") {
		t.Fatalf("raw sub-agent tool output reached model: %q", childSaw)
	}
	if !strings.Contains(childSaw, "SUBAGENT_COMPRESSED") {
		t.Fatalf("compressed sub-agent tool output never reached model: %q", childSaw)
	}
}
