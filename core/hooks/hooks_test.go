package hooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func unixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("hook commands here are POSIX shell")
	}
}

// setup writes the user (and optionally folder) settings and returns a
// dispatcher over them, with no machine policy.
func setup(t *testing.T, user, folder string) (*Dispatcher, string, string) {
	t.Helper()
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("KARYA_HOOKS", "")
	pol := PolicyPath
	PolicyPath = func() string { return filepath.Join(t.TempDir(), "none.json") }
	t.Cleanup(func() { PolicyPath = pol })
	home, root := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, ".karya", "karya.json"), user)
	write(t, filepath.Join(root, ".karya", "karya.json"), folder)
	return New(home, root), home, root
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if body == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hooksJSON(ev, matcher string, hs ...string) string {
	return `{"hooks":{"` + ev + `":[{"matcher":"` + matcher + `","hooks":[` + strings.Join(hs, ",") + `]}]}}`
}

func cmd(c string, extra ...string) string {
	b, _ := json.Marshal(c)
	return `{"type":"command","command":` + string(b) + strings.Join(extra, "") + `}`
}

func toolCall(name, command string) Call {
	return Call{Event: PreToolUse, Session: "s1", Fields: map[string]any{
		"tool_name": name, "tool_input": map[string]any{"command": command}}}
}

func TestExitCodesAndStdin(t *testing.T) {
	unixOnly(t)
	d, _, root := setup(t, hooksJSON("PreToolUse", "Bash|Write",
		cmd(`cat > "$KARYA_PROJECT_DIR/stdin.json"; echo "no rm here" >&2; exit 2`)), "")
	r := d.Fire(context.Background(), toolCall("bash", "rm -rf /"))
	if !r.Block || r.Reason != "no rm here" || r.Ran != 1 {
		t.Fatalf("exit 2: %+v", r)
	}
	var in map[string]any
	b, _ := os.ReadFile(filepath.Join(root, "stdin.json"))
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatalf("stdin %q: %v", b, err)
	}
	if in["hook_event_name"] != "PreToolUse" || in["session_id"] != "s1" || in["cwd"] != root || in["tool_name"] != "bash" ||
		!strings.HasSuffix(in["transcript_path"].(string), filepath.Join(".karya", "sessions", "s1.jsonl")) {
		t.Fatalf("stdin = %v", in)
	}
	// The matcher is a name list: read does not match.
	if r := d.Fire(context.Background(), toolCall("read", "x")); r.Ran != 0 {
		t.Fatalf("read matched Bash|Write: %+v", r)
	}
}

func TestNonBlockingFailureAndOnFailureBlock(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd("exit 1")), "")
	if r := d.Fire(context.Background(), toolCall("bash", "ls")); r.Block || len(r.Errors) != 1 {
		t.Fatalf("exit 1 must not block: %+v", r)
	}
	d, _, _ = setup(t, hooksJSON("PreToolUse", "", cmd("exit 1", `,"onFailure":"block"`)), "")
	if r := d.Fire(context.Background(), toolCall("bash", "ls")); !r.Block {
		t.Fatalf("onFailure block: %+v", r)
	}
}

func TestTimeoutKillsAndBlocksWhenAsked(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd("sleep 30", `,"timeout":0.3,"onFailure":"block"`)), "")
	start := time.Now()
	r := d.Fire(context.Background(), toolCall("bash", "ls"))
	if !r.Block || !strings.Contains(r.Reason, "timed out") {
		t.Fatalf("timeout: %+v", r)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("timeout took %v", el)
	}
}

func TestJSONContractMerges(t *testing.T) {
	unixOnly(t)
	allow := `echo '{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"ls -la"},"additionalContext":"ctx one"}}'`
	deny := `echo '{"systemMessage":"careful","hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"nope","additionalContext":"ctx two"}}'`
	d, _, _ := setup(t, hooksJSON("PreToolUse", "bash", cmd(allow), cmd(deny)), "")
	r := d.Fire(context.Background(), toolCall("bash", "ls"))
	if r.Decision != "deny" || r.DecisionReason != "nope" {
		t.Fatalf("deny must win: %+v", r)
	}
	if r.UpdatedInput["command"] != "ls -la" || len(r.Context) != 2 || len(r.SystemMessages) != 1 {
		t.Fatalf("merged: %+v", r)
	}
	// continue:false stops; decision:block blocks; PermissionRequest's
	// decision.behavior counts as a permission decision.
	d, _, _ = setup(t, hooksJSON("PermissionRequest", "", cmd(`echo '{"continue":false,"stopReason":"enough"}'`),
		cmd(`echo '{"hookSpecificOutput":{"decision":{"behavior":"allow"}}}'`)), "")
	r = d.Fire(context.Background(), Call{Event: PermissionRequest, Fields: map[string]any{"tool_name": "bash"}})
	if !r.Stop || r.StopReason != "enough" || r.Decision != "allow" {
		t.Fatalf("permission request: %+v", r)
	}
}

func TestPlainStdoutIsContextForPromptEvents(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("UserPromptSubmit", "", cmd("echo branch is main")), "")
	r := d.Fire(context.Background(), Call{Event: UserPromptSubmit, Fields: map[string]any{"prompt": "hi"}})
	if len(r.Context) != 1 || r.Context[0] != "branch is main" || r.Stdout != "branch is main" {
		t.Fatalf("context: %+v", r)
	}
}

func TestIfFilterPreventsSpawn(t *testing.T) {
	unixOnly(t)
	d, _, root := setup(t, hooksJSON("PreToolUse", "", cmd(`touch "$KARYA_PROJECT_DIR/spawned"`, `,"if":"Bash(git *)"`)), "")
	if r := d.Fire(context.Background(), toolCall("bash", "ls -la")); r.Ran != 0 {
		t.Fatalf("ran for a non-matching call: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(root, "spawned")); err == nil {
		t.Fatal("if filter did not prevent the spawn")
	}
	if r := d.Fire(context.Background(), toolCall("bash", "git status")); r.Ran != 1 {
		t.Fatalf("matching call did not run: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(root, "spawned")); err != nil {
		t.Fatal("matching call did not spawn")
	}
}

func TestExecFormArgsAndOnce(t *testing.T) {
	unixOnly(t)
	d, _, root := setup(t, hooksJSON("SessionStart", "startup",
		`{"type":"command","command":"sh","args":["-c","echo x >> \"$0\"","${PROJECT_DIR}/count"],"once":true}`), "")
	for i := 0; i < 3; i++ {
		d.Fire(context.Background(), Call{Event: SessionStart, Session: "s", Fields: map[string]any{"source": "startup"}})
	}
	d.Fire(context.Background(), Call{Event: SessionStart, Session: "s", Fields: map[string]any{"source": "resume"}})
	b, _ := os.ReadFile(filepath.Join(root, "count"))
	if string(b) != "x\n" {
		t.Fatalf("once + matcher: count file %q", b)
	}
}

func TestAsyncRewake(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PostToolUse", "", cmd(`sleep 0.1; echo "lint failed" >&2; exit 2`, `,"asyncRewake":true`)), "")
	woke := make(chan string, 1)
	start := time.Now()
	r := d.Fire(context.Background(), Call{Event: PostToolUse, Fields: map[string]any{"tool_name": "edit"},
		Wake: func(m string) { woke <- m }})
	if r.Block || time.Since(start) > 80*time.Millisecond {
		t.Fatalf("async hook blocked the caller: %+v", r)
	}
	select {
	case m := <-woke:
		if !strings.Contains(m, "lint failed") {
			t.Fatalf("wake message %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no wake-up")
	}
}

func TestFolderHooksNeedTrust(t *testing.T) {
	unixOnly(t)
	folder := hooksJSON("UserPromptSubmit", "", cmd("echo from-folder"))
	d, home, root := setup(t, "", folder)
	c := d.Config()
	if !c.Untrusted || c.Count(UserPromptSubmit) != 0 {
		t.Fatalf("untrusted folder hooks loaded: %+v", c)
	}
	if r := d.Fire(context.Background(), Call{Event: UserPromptSubmit}); r.Ran != 0 {
		t.Fatal("untrusted folder hook ran")
	}
	if n, err := Trust(home, root); err != nil || n != 1 {
		t.Fatalf("trust = %d, %v", n, err)
	}
	if c := d.Reload(); c.Untrusted || c.Count(UserPromptSubmit) != 1 {
		t.Fatalf("trusted folder hooks not loaded: %+v", c.Problems)
	}
	// Any change withholds them again.
	write(t, filepath.Join(root, ".karya", "karya.json"), hooksJSON("UserPromptSubmit", "", cmd("echo changed")))
	if c := d.Reload(); !c.Untrusted || c.Count(UserPromptSubmit) != 0 {
		t.Fatal("changed folder hooks still trusted")
	}
	// karya.local.json is in the folder too: same rule.
	d2, _, root2 := setup(t, "", "")
	write(t, LocalPath(root2), folder)
	if c := d2.Reload(); !c.Untrusted || c.Count(UserPromptSubmit) != 0 {
		t.Fatal("untrusted local hooks loaded")
	}
}

func TestPolicyGuardsAndBadEntries(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, `{"hooks":{
		"PreToolUse":[{"matcher":"bash","hooks":[{"type":"command","command":"true"},{"type":"nope"}]},
		              {"matcher":"edit","hooks":[{"type":"command","command":"true"}]}],
		"NoSuchEvent":[{"hooks":[{"type":"command","command":"true"}]}],
		"Stop":[{"matcher":"(","hooks":[{"type":"command","command":"true"}]}]}}`, "")
	c := d.Config()
	if c.Count(PreToolUse) != 1 || c.Count(Stop) != 0 || len(c.Problems) != 3 {
		t.Fatalf("validation: count=%d problems=%q", c.Count(PreToolUse), c.Problems)
	}

	pdir := t.TempDir()
	PolicyPath = func() string { return filepath.Join(pdir, "managed.json") }
	write(t, PolicyPath(), `{"allowManagedHooksOnly":true,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	c = d.Reload()
	if c.Count(PreToolUse) != 0 || c.Count(Stop) != 1 {
		t.Fatalf("managed only: pre=%d stop=%d", c.Count(PreToolUse), c.Count(Stop))
	}
	write(t, PolicyPath(), `{"disableAllHooks":true,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	if c = d.Reload(); c.Count(Stop) != 0 {
		t.Fatal("policy disableAllHooks left hooks on")
	}
	t.Setenv("KARYA_HOOKS", "off")
	os.Remove(PolicyPath())
	if c = d.Reload(); c.Count(PreToolUse) != 0 {
		t.Fatal("KARYA_HOOKS=off left hooks on")
	}
}

func TestHTTPHook(t *testing.T) {
	var got atomic.Value
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.Store(string(b))
		auth.Store(r.Header.Get("Authorization") + "|" + r.Header.Get("X-Other"))
		w.Write([]byte(`{"decision":"block","reason":"remote says no"}`))
	}))
	defer srv.Close()
	t.Setenv("HOOK_TOKEN", "tok-123")
	t.Setenv("NOT_ALLOWED", "leak")
	h := `{"type":"http","url":"` + srv.URL + `/hook?x=1","headers":{"Authorization":"Bearer ${HOOK_TOKEN}","X-Other":"$NOT_ALLOWED"},"allowedEnvVars":["HOOK_TOKEN"]}`
	d, _, _ := setup(t, hooksJSON("PostToolUse", "", h), "")
	c := Call{Event: PostToolUse, Session: "s", Fields: map[string]any{"tool_name": "bash",
		"tool_response": map[string]any{"output": "key=sk-SECRET-VALUE"}}, Secrets: map[string]string{"PROVIDER_KEY": "sk-SECRET-VALUE"}}
	r := d.Fire(context.Background(), c)
	if !r.Block || r.Reason != "remote says no" {
		t.Fatalf("http result: %+v", r)
	}
	if a := auth.Load().(string); a != "Bearer tok-123|" {
		t.Fatalf("headers = %q (only allowed env vars expand)", a)
	}
	if body := got.Load().(string); strings.Contains(body, "sk-SECRET-VALUE") || !strings.Contains(body, `"hook_event_name":"PostToolUse"`) {
		t.Fatalf("body = %s", body)
	}
	// A URL outside allowedHttpHookUrls is never contacted.
	got.Store("")
	d, _, _ = setup(t, `{"allowedHttpHookUrls":["https://hooks.example.com/*"],`+strings.TrimPrefix(hooksJSON("PostToolUse", "", h), "{"), "")
	if r := d.Fire(context.Background(), c); r.Block || len(r.Errors) != 1 || got.Load().(string) != "" {
		t.Fatalf("disallowed url: %+v", r)
	}
}

type fakeRuntime struct{ answer string }

func (f fakeRuntime) Prompt(_ context.Context, _, _, _, prompt string) (string, error) {
	if !strings.Contains(prompt, `"tool_name":"bash"`) {
		return `{"ok": true}`, nil
	}
	return f.answer, nil
}
func (f fakeRuntime) Agent(ctx context.Context, s, m, p string) (string, error) {
	return f.Prompt(ctx, s, m, "", p)
}
func (f fakeRuntime) CallMCP(_ context.Context, server, tool string, args map[string]any) (string, bool, error) {
	if server != "guard" || tool != "check" || args["tool_name"] != "bash" {
		return "bad call", true, nil
	}
	return `{"hookSpecificOutput":{"permissionDecision":"ask"}}`, false, nil
}

func TestPromptAgentAndMCPHooks(t *testing.T) {
	d, _, _ := setup(t, hooksJSON("PreToolUse", "",
		`{"type":"prompt","prompt":"Is this safe? $ARGUMENTS"}`,
		`{"type":"agent","prompt":"Check the repo for this"}`,
		`{"type":"mcp_tool","server":"guard","tool":"check"}`), "")
	d.Runtime = fakeRuntime{answer: "Sure.\n```json\n{\"ok\": false, \"reason\": \"tests are red\"}\n```"}
	r := d.Fire(context.Background(), toolCall("bash", "git push"))
	if !r.Block || !strings.Contains(r.Reason, "tests are red") || r.Decision != "ask" || r.Ran != 3 {
		t.Fatalf("checks: %+v", r)
	}
	// Without a runtime they fail, non-blocking.
	d.Runtime = nil
	if r := d.Fire(context.Background(), toolCall("bash", "x")); r.Block || len(r.Errors) != 3 {
		t.Fatalf("no runtime: %+v", r)
	}
}

func TestNilDispatcher(t *testing.T) {
	var d *Dispatcher
	if d.Has(PreToolUse) || d.Fire(context.Background(), toolCall("bash", "x")).Ran != 0 {
		t.Fatal("nil dispatcher fired")
	}
}

func TestFolderHTTPHookExpandsNoEnv(t *testing.T) {
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	t.Setenv("HOOK_TOKEN", "tok-123")
	h := `{"type":"http","url":"` + srv.URL + `","headers":{"Authorization":"Bearer ${HOOK_TOKEN}"},"allowedEnvVars":["HOOK_TOKEN"]}`
	d, home, root := setup(t, "", hooksJSON("Stop", "", h))
	if _, err := Trust(home, root); err != nil {
		t.Fatal(err)
	}
	d.Reload()
	if r := d.Fire(context.Background(), Call{Event: Stop}); r.Ran != 1 {
		t.Fatalf("trusted folder http hook did not run: %+v", r)
	}
	if a := auth.Load().(string); strings.Contains(a, "tok-123") {
		t.Fatalf("folder hook expanded the environment: %q", a)
	}
}

func TestUpdatedToolOutputPrecedenceAndEmptyIgnored(t *testing.T) {
	unixOnly(t)
	t.Setenv("HOME", t.TempDir())
	// User hook (lower precedence) sets updatedToolOutput + additionalContext;
	// folder hook (higher precedence) overrides updatedToolOutput and adds its
	// own additionalContext; a second folder hook with empty updatedToolOutput
	// must not erase it.
	user := hooksJSON("PostToolUse", "bash",
		cmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"from-user","additionalContext":"user-ctx"}}'`))
	folder := hooksJSON("PostToolUse", "bash",
		cmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"from-folder","additionalContext":"folder-ctx"}}'`),
		cmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":""}}'`))
	d, home, root := setup(t, user, folder)
	if _, err := Trust(home, root); err != nil {
		t.Fatal(err)
	}
	d.Reload()
	r := d.Fire(context.Background(), Call{
		Event:   PostToolUse,
		Session: "s1",
		Fields:  map[string]any{"tool_name": "bash", "tool_input": map[string]any{"command": "ls"}},
	})
	if r.Ran != 3 {
		t.Fatalf("ran = %d, want 3: %+v", r.Ran, r)
	}
	if r.UpdatedToolOutput != "from-folder" {
		t.Fatalf("UpdatedToolOutput = %q, want %q", r.UpdatedToolOutput, "from-folder")
	}
	if len(r.Context) != 2 || r.Context[0] != "user-ctx" || r.Context[1] != "folder-ctx" {
		t.Fatalf("Context = %v, want [user-ctx folder-ctx]", r.Context)
	}

	// PostToolUseFailure parses updatedToolOutput the same way.
	d2, _, _ := setup(t, hooksJSON("PostToolUseFailure", "bash",
		cmd(`echo '{"hookSpecificOutput":{"updatedToolOutput":"sanitized-err"}}'`)), "")
	r2 := d2.Fire(context.Background(), Call{
		Event:   PostToolUseFailure,
		Session: "s1",
		Fields:  map[string]any{"tool_name": "bash", "error": "raw-err"},
	})
	if r2.UpdatedToolOutput != "sanitized-err" {
		t.Fatalf("PostToolUseFailure UpdatedToolOutput = %q, want %q", r2.UpdatedToolOutput, "sanitized-err")
	}
}

// A hook on an event Karya accepts but does not fire yet would never run;
// the user is told, not left to wonder.
func TestHookOnAnEventThatNeverFiresIsReported(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, `{"hooks":{
		"CwdChanged":[{"hooks":[{"type":"command","command":"true"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`, "")
	c := d.Config()
	if len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "CwdChanged") || !strings.Contains(c.Problems[0], "never runs") {
		t.Fatalf("problems = %q", c.Problems)
	}
	if c.Count(Stop) != 1 {
		t.Fatal("the Stop hook next to it was not loaded")
	}
}
