//go:build !windows

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/worktree"
)

// End-to-end checks of the features that meet in one turn: user slash
// commands, hooks, memory, output styles, the pinned system prompt, rules
// files, usage frames, web tools, prompt-cache marks, sub-agents and the
// advisor. Each drives the built karya binary (-p) against a scripted fake
// model in a fresh $HOME and folder.

// echoThenDone runs calls on the user's message and says "done." after.
func echoThenDone(calls ...toolCall) func(apiCall) reply {
	return func(c apiCall) reply {
		if c.afterTool() {
			return reply{text: "done."}
		}
		return reply{calls: calls}
	}
}

// 1. A folder command with $ARGUMENTS and allowed-tools: the prompt is
// expanded, the allowed call runs, the other is refused, even in bypass.
func TestSlashCommandAllowedTools(t *testing.T) {
	script := echoThenDone(
		toolCall{"bash", map[string]any{"command": "echo allowed-ran"}},
		toolCall{"bash", map[string]any{"command": "touch pwned"}},
	)
	api := newFakeAPI(t, "openai", script)
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, ".karya", "commands", "shout.md"),
		"---\ndescription: echo things\nallowed-tools: Bash(echo *)\n---\nPlease echo this: $ARGUMENTS\n")

	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "/shout hello brave world")
	mustOK(t, r)
	if got := api.all()[0].lastUser(); !strings.Contains(got, "Please echo this: hello brave world") || strings.Contains(got, "/shout") {
		t.Fatalf("the model got %q, not the expanded command", got)
	}
	if c := findCall(t, r, "allowed-ran"); c.IsError {
		t.Fatalf("allowed call failed: %+v", c)
	}
	if c := findCall(t, r, "Not allowed: /shout"); !c.IsError {
		t.Fatalf("refusal not an error: %+v", c)
	}
	if exists(filepath.Join(dir, "pwned")) {
		t.Fatal("a tool outside allowed-tools ran")
	}

	// Control: the same calls without the command run both.
	plain := folder(t)
	r = e.runJSON(plain, "fake/m1", nil, "--bypass", "hello brave world")
	mustOK(t, r)
	if !exists(filepath.Join(plain, "pwned")) {
		t.Fatalf("without the command the second call should run: %+v", callsOf(r))
	}
}

// 2. Hooks: a trusted user-level PreToolUse hook blocks rm, a
// UserPromptSubmit hook's output reaches the model inside the reminder
// envelope of the same turn, and a folder hook nobody trusted does not run.
func TestHooksBlockAndAddContext(t *testing.T) {
	api := newFakeAPI(t, "openai", echoThenDone(
		toolCall{"bash", map[string]any{"command": "rm -f victim.txt"}},
		toolCall{"bash", map[string]any{"command": "echo hook-allowed"}},
	))
	home := t.TempDir()
	guard := filepath.Join(home, "guard.sh")
	writeFile(t, guard, "#!/bin/sh\ninput=$(cat)\ncase \"$input\" in *'\"command\":\"rm '*) echo 'rm is not allowed here' >&2; exit 2;; esac\nexit 0\n")
	userMark := filepath.Join(home, "user-hook-ran")
	hooksCfg := map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "Bash", "hooks": []any{
			map[string]any{"type": "command", "command": fmt.Sprintf("sh %q", guard)}}}},
		"UserPromptSubmit": []any{map[string]any{"hooks": []any{
			map[string]any{"type": "command", "command": fmt.Sprintf("touch %q; echo HOOK-CTX-7731", userMark)}}}},
	}
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, map[string]any{"hooks": hooksCfg}))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, "victim.txt"), "keep me")
	folderMark := filepath.Join(dir, "folder-hook-ran")
	writeFile(t, filepath.Join(dir, ".karya", "karya.json"), fmt.Sprintf(
		`{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"touch %s"}]}]}}`, folderMark))

	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "clean up please")
	mustOK(t, r)
	if !exists(filepath.Join(dir, "victim.txt")) {
		t.Fatal("rm ran despite the PreToolUse hook")
	}
	if c := findCall(t, r, "rm is not allowed here"); !c.IsError || !strings.Contains(c.Output, "Blocked by a PreToolUse hook") {
		t.Fatalf("rm call: %+v", c)
	}
	if c := findCall(t, r, "hook-allowed"); c.IsError {
		t.Fatalf("echo was blocked: %+v", c)
	}
	first := api.all()[0].lastUser()
	open, end := strings.Index(first, "<system-reminder>"), strings.Index(first, "</system-reminder>")
	at := strings.Index(first, "HOOK-CTX-7731")
	if open < 0 || at < open || end < at {
		t.Fatalf("hook context not inside the reminder envelope of the first request: %q", first)
	}
	if !strings.Contains(first, "clean up please") {
		t.Fatalf("prompt lost: %q", first)
	}
	if !exists(userMark) {
		t.Fatal("control: the user-level UserPromptSubmit hook did not run")
	}
	if exists(folderMark) {
		t.Fatal("an untrusted folder hook ran")
	}

	// Control: once the user trusts the folder's hooks, the same hook runs.
	e.stopServer(dir) // the server loaded hooks at start
	if n, err := hooks.Trust(e.home, dir); err != nil || n != 1 {
		t.Fatalf("trust: %d %v", n, err)
	}
	mustOK(t, e.runJSON(dir, "fake/m1", nil, "--bypass", "again"))
	if !exists(folderMark) {
		t.Fatal("control: the trusted folder hook did not run")
	}
}

// 3. Memory: memory_write saves a memory whose index line a new session sees
// in its system prompt; a secret-looking value is refused and not saved.
func TestMemoryReachesNextSession(t *testing.T) {
	// Built at run time so no secret-shaped literal sits in the source.
	secret := "sk-" + "proj-" + strings.Repeat("Ab3", 10)
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		if !strings.Contains(c.lastUser(), "REMEMBER") {
			return reply{text: "nothing to do."}
		}
		if c.afterTool() {
			return reply{text: "saved."}
		}
		return reply{calls: []toolCall{
			viaCallTool("memory_write", map[string]any{"file": "build-cmds.md", "title": "Build commands",
				"hook": "how to build MEMHOOK-5521", "type": "fact", "body": "Run make all."}),
			viaCallTool("memory_write", map[string]any{"file": "creds.md", "title": "Creds",
				"hook": "the api key", "type": "fact", "body": "the key is " + secret}),
		}}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)

	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "REMEMBER how we build")
	mustOK(t, r)
	if c := findCall(t, r, "build-cmds.md"); c.IsError || c.Tool != "memory_write" {
		t.Fatalf("good write: %+v", c)
	}
	if c := findCall(t, r, "content_secret"); !c.IsError {
		t.Fatalf("secret write not refused: %+v", c)
	}

	r = e.runJSON(dir, "fake/m1", nil, "a fresh session")
	mustOK(t, r)
	calls := api.all()
	sys := calls[len(calls)-1].systemText()
	if !strings.Contains(sys, "- [Build commands](build-cmds.md) — how to build MEMHOOK-5521") {
		t.Fatalf("the new session's system prompt lacks the memory index line:\n%s", sys)
	}
	if strings.Contains(sys, "creds.md") || strings.Contains(calls[len(calls)-1].allText(), secret) {
		t.Fatal("the refused secret memory reached the index")
	}
}

// sameSystem fails unless every request carries the same system prompt bytes.
func sameSystem(t *testing.T, what string, calls []apiCall) {
	t.Helper()
	if len(calls) < 2 {
		t.Fatalf("%s: %d requests, want at least 2", what, len(calls))
	}
	for i, c := range calls[1:] {
		if string(c.System) != string(calls[0].System) {
			t.Fatalf("%s: request %d's system prompt differs from the first:\nfirst: %.400s\nlater: %.400s", what, i+1, calls[0].System, c.System)
		}
	}
	if len(calls[0].System) == 0 {
		t.Fatalf("%s: no system prompt sent", what)
	}
}

// 4. An output style set in the folder's karya.json reaches the model (on
// the user side), and three turns of one session send the same system
// prompt bytes.
func TestOutputStyleAndStableSystemPrompt(t *testing.T) {
	for _, style := range []string{"openai", "anthropic"} {
		t.Run(style, func(t *testing.T) {
			api := newFakeAPI(t, style, func(apiCall) reply { return reply{text: "fine."} })
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			writeFile(t, filepath.Join(dir, ".karya", "karya.json"), `{"outputStyle":"concise"}`)
			idle := []string{"KARYA_IDLE=120s"} // one server for all three turns
			mustOK(t, e.runJSON(dir, "fake/m1", idle, "turn one"))
			mustOK(t, e.runJSON(dir, "fake/m1", idle, "-c", "turn two"))
			mustOK(t, e.runJSON(dir, "fake/m1", idle, "-c", "turn three"))
			calls := api.all()
			if len(calls) != 3 {
				t.Fatalf("%d requests, want 3", len(calls))
			}
			const styleText = "Keep answers as short as they can be"
			if !strings.Contains(calls[0].lastUser(), styleText) {
				t.Fatalf("the concise style is not in the first turn's message: %q", calls[0].lastUser())
			}
			if strings.Contains(calls[0].systemText(), styleText) {
				t.Fatal("the style went into the system prompt (it must ride on the user side)")
			}
			if !strings.Contains(calls[2].lastUser(), "turn three") || !strings.Contains(calls[2].allText(), "turn one") {
				t.Fatalf("-c did not continue the session: %q", calls[2].allText())
			}
			sameSystem(t, "three turns", calls)
		})
	}
}

// 5. The pinned prompt survives a server restart: kill the server between
// turns, -c resumes with the same system prompt bytes even though the
// rules file changed meanwhile; a new session sees the new rules.
func TestPromptSnapshotAcrossRestart(t *testing.T) {
	for _, style := range []string{"openai", "anthropic"} {
		t.Run(style, func(t *testing.T) {
			api := newFakeAPI(t, style, func(apiCall) reply { return reply{text: "fine."} })
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			writeFile(t, filepath.Join(dir, "AGENTS.md"), "Rule: RULES-V1.\n")
			r := e.runJSON(dir, "fake/m1", nil, "first")
			mustOK(t, r)
			if !exists(filepath.Join(dir, ".karya", "prompts", r.Session+".json")) {
				t.Fatalf("no prompt snapshot for session %s", r.Session)
			}
			e.stopServer(dir)
			writeFile(t, filepath.Join(dir, "AGENTS.md"), "Rule: RULES-V2.\n")

			r2 := e.runJSON(dir, "fake/m1", nil, "-c", "second")
			mustOK(t, r2)
			if r2.Session != r.Session {
				t.Fatalf("-c started session %s, want %s", r2.Session, r.Session)
			}
			calls := api.all()
			sameSystem(t, "across the restart", calls[:2])
			if !strings.Contains(calls[1].systemText(), "RULES-V1") {
				t.Fatal("resumed session lost its pinned rules")
			}

			mustOK(t, e.runJSON(dir, "fake/m1", nil, "a new session"))
			calls = api.all()
			if !strings.Contains(calls[2].systemText(), "RULES-V2") {
				t.Fatalf("a new session did not compose a fresh prompt (%d calls):\n%s", len(calls), calls[2].systemText())
			}
		})
	}
}

// 6. Rules come from one file per scope: AGENTS.md wins over CLAUDE.md;
// CLAUDE.md alone is used.
func TestRulesOneSource(t *testing.T) {
	api := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "fine."} })
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))

	both := folder(t)
	writeFile(t, filepath.Join(both, "AGENTS.md"), "AGENTS-RULE-111\n")
	writeFile(t, filepath.Join(both, "CLAUDE.md"), "CLAUDE-RULE-222\n")
	mustOK(t, e.runJSON(both, "fake/m1", nil, "hi"))
	sys := api.all()[0].systemText()
	if !strings.Contains(sys, "AGENTS-RULE-111") || strings.Contains(sys, "CLAUDE-RULE-222") {
		t.Fatalf("both files present: want only AGENTS.md in the prompt:\n%s", sys)
	}

	only := folder(t)
	writeFile(t, filepath.Join(only, "CLAUDE.md"), "CLAUDE-RULE-333\n")
	mustOK(t, e.runJSON(only, "fake/m1", nil, "hi"))
	if sys := api.all()[1].systemText(); !strings.Contains(sys, "CLAUDE-RULE-333") {
		t.Fatalf("CLAUDE.md alone is not used:\n%s", sys)
	}
}

// 7. The usage frame carries the provider-reported prompt size as
// context_tokens, and no context_window unless the model's window is known.
func TestContextUsageFrame(t *testing.T) {
	api := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "fine."} })
	api.promptTokens = 5150
	known := newFakeAPI(t, "openai", func(apiCall) reply { return reply{text: "fine."} })
	known.promptTokens = 777
	cfg := configJSON(map[string]*fakeAPI{"fake": api, "sized": known}, nil)
	cfg = strings.Replace(cfg, `"sized":{`, `"sized":{"models":{"m1":{"context":64000}},`, 1)
	e := newEnv(t, cfg)

	usage := func(frames []map[string]any) map[string]any {
		var u map[string]any
		for _, f := range frames {
			if f["kind"] == "usage" {
				u, _ = f["usage"].(map[string]any)
			}
		}
		return u
	}
	frames, se := e.runStream(folder(t), "fake/m1", nil, "hi")
	u := usage(frames)
	if u == nil || u["context_tokens"] != float64(5150) {
		t.Fatalf("usage frame %v, want context_tokens 5150\nstderr: %s", u, se)
	}
	if _, ok := u["context_window"]; ok {
		t.Fatalf("context_window %v reported for a model whose window is unknown", u["context_window"])
	}

	frames, se = e.runStream(folder(t), "sized/m1", nil, "hi")
	u = usage(frames)
	if u == nil || u["context_tokens"] != float64(777) || u["context_window"] != float64(64000) {
		t.Fatalf("known window: usage frame %v, want context_tokens 777 and context_window 64000\nstderr: %s", u, se)
	}
}

// noBrowser makes the web tools fall through to plain HTTP: the Playwright
// CLI and the headless browser are a script that fails at once, so no real
// browser on this machine is started. (The browser transport still waits
// its full 15 s for a DevTools port from a browser that already exited.)
func noBrowser(t *testing.T) []string {
	t.Helper()
	fail := filepath.Join(t.TempDir(), "no-browser")
	writeFile(t, fail, "#!/bin/sh\nexit 1\n")
	os.Chmod(fail, 0o700)
	return []string{"KARYA_WEB=on", "KARYA_PLAYWRIGHT_CLI=" + fail, "KARYA_BROWSER=" + fail}
}

// 8. web_fetch to a host that is not preapproved asks in default mode (and
// -p declines, so the page is never fetched), runs in bypass, and
// KARYA_WEB=off leaves the web tools out.
func TestWebFetchPermission(t *testing.T) {
	var hits atomic.Int32
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html><head><title>Local page</title></head><body><p>PAGE-BODY-9090</p></body></html>"))
	}))
	t.Cleanup(page.Close)
	api := newFakeAPI(t, "openai", echoThenDone(viaCallTool("web_fetch", map[string]any{"url": page.URL + "/doc"})))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	web := noBrowser(t)

	frames, se := e.runStream(folder(t), "fake/m1", web, "read the page")
	asked, failed := false, false
	for _, f := range frames {
		switch f["kind"] {
		case "ask":
			asked = true
		case "tool_result":
			failed = f["is_error"] == true
		}
	}
	if !asked || !failed || hits.Load() != 0 {
		t.Fatalf("default mode: asked=%v result-failed=%v page hits=%d\nstderr: %s", asked, failed, hits.Load(), se)
	}
	if !strings.Contains(string(api.all()[0].Tools), "web_fetch") {
		t.Fatal("web_fetch is not offered with KARYA_WEB on")
	}

	r := e.runJSON(folder(t), "fake/m1", web, "--bypass", "read the page")
	mustOK(t, r)
	if c := findCall(t, r, "PAGE-BODY-9090"); c.IsError || c.Tool != "web_fetch" {
		t.Fatalf("bypass fetch: %+v", c)
	}
	if hits.Load() == 0 {
		t.Fatal("the page was never requested")
	}

	n := len(api.all())
	r = e.runJSON(folder(t), "fake/m1", []string{"KARYA_WEB=off"}, "--bypass", "read the page")
	for _, c := range api.all()[n:] {
		if strings.Contains(string(c.Tools), "web_fetch") || strings.Contains(string(c.Tools), "web_search") {
			t.Fatal("KARYA_WEB=off still offers the web tools")
		}
	}
	for _, c := range callsOf(r) {
		if c.Tool == "web_fetch" && !c.IsError {
			t.Fatalf("web_fetch ran with KARYA_WEB=off: %+v", c)
		}
	}
}

// 9. Prompt-cache marks: an Anthropic-style API gets 1 to 4 cache_control
// breakpoints on every request and the same tools and system bytes turn to
// turn; an OpenAI-style API gets prompt_cache_key = the session id.
func TestPromptCacheMarks(t *testing.T) {
	t.Run("anthropic", func(t *testing.T) {
		api := newFakeAPI(t, "anthropic", echoThenDone(toolCall{"bash", map[string]any{"command": "echo cached"}}))
		e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
		dir := folder(t)
		idle := []string{"KARYA_IDLE=120s"} // one server: the restart case is TestPromptSnapshotAcrossRestart
		mustOK(t, e.runJSON(dir, "fake/m1", idle, "--bypass", "turn one"))
		mustOK(t, e.runJSON(dir, "fake/m1", idle, "--bypass", "-c", "turn two"))
		calls := api.all()
		if len(calls) != 4 {
			t.Fatalf("%d requests, want 4 (two per turn)", len(calls))
		}
		for i, c := range calls {
			if n := strings.Count(string(c.Raw), `"cache_control"`); n < 1 || n > 4 {
				t.Fatalf("request %d has %d cache_control breakpoints, want 1..4:\n%s", i, n, c.Raw)
			}
			if string(c.Tools) != string(calls[0].Tools) {
				t.Fatalf("request %d's tools differ from the first's", i)
			}
		}
		sameSystem(t, "anthropic turns", calls)
		// The transcript prefix is the same too: turn two starts with turn
		// one's messages (marks aside).
		strip := func(m map[string]any) string { return strings.Join(collectText(m["content"]), "\n") }
		if len(calls[2].Messages) < len(calls[1].Messages) {
			t.Fatal("turn two dropped history")
		}
		for i, m := range calls[1].Messages {
			if strip(m) != strip(calls[2].Messages[i]) {
				t.Fatalf("message %d changed between turns:\n%q\n%q", i, strip(m), strip(calls[2].Messages[i]))
			}
		}
	})
	t.Run("openai", func(t *testing.T) {
		api := newFakeAPI(t, "openai", echoThenDone(toolCall{"bash", map[string]any{"command": "echo cached"}}))
		e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
		dir := folder(t)
		idle := []string{"KARYA_IDLE=120s"}
		r := e.runJSON(dir, "fake/m1", idle, "--bypass", "turn one")
		mustOK(t, r)
		mustOK(t, e.runJSON(dir, "fake/m1", idle, "--bypass", "-c", "turn two"))
		calls := api.all()
		if len(calls) != 4 || r.Session == "" {
			t.Fatalf("%d requests, session %q", len(calls), r.Session)
		}
		for i, c := range calls {
			if c.CacheKey != r.Session {
				t.Fatalf("request %d: prompt_cache_key %q, want the session id %q", i, c.CacheKey, r.Session)
			}
		}
		sameSystem(t, "openai turns", calls)
	})
}

// 10. A sub-agent's requests go to the turn's model with the task prompt;
// the advisor's go to KARYA_ADVISOR_MODEL with the session transcript.
func TestSubagentAndAdvisorRouting(t *testing.T) {
	main := newFakeAPI(t, "openai", func(c apiCall) reply {
		u := c.lastUser()
		switch {
		case strings.Contains(u, "CHILD-TASK-41"): // the general sub-agent
			return reply{text: "child report CHILD-OK"}
		case strings.Contains(u, "DELEGATE") && !c.afterTool():
			return reply{calls: []toolCall{viaCallTool("task", map[string]any{"prompt": "CHILD-TASK-41: list the files", "description": "child"})}}
		case strings.Contains(u, "CONSULT") && !c.afterTool():
			return reply{calls: []toolCall{viaCallTool("task", map[string]any{"prompt": "ADVISOR-Q-58: is the plan sound?", "agent": "advisor", "description": "review"})}}
		}
		return reply{text: "done."}
	})
	adv := newFakeAPI(t, "openai", func(c apiCall) reply { return reply{text: "advisor says ADVICE-OK"} })
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": main, "strong": adv}, nil))
	dir := folder(t)
	advEnv := []string{"KARYA_ADVISOR_MODEL=strong/big"}

	r := e.runJSON(dir, "fake/m1", advEnv, "--bypass", "DELEGATE this please")
	mustOK(t, r)
	if c := findCall(t, r, "CHILD-OK"); c.IsError || c.Tool != "task" {
		t.Fatalf("task call: %+v", c)
	}
	if len(main.where(func(c apiCall) bool { return strings.Contains(c.lastUser(), "CHILD-TASK-41") })) == 0 {
		t.Fatal("the sub-agent's request did not reach the turn's model")
	}
	if len(adv.all()) != 0 {
		t.Fatal("a general sub-agent used the advisor's model")
	}

	r = e.runJSON(dir, "fake/m1", advEnv, "--bypass", "-c", "CONSULT the advisor TRANSCRIPT-PROBE-77")
	mustOK(t, r)
	if c := findCall(t, r, "ADVICE-OK"); c.IsError || c.Tool != "task" {
		t.Fatalf("advisor call: %+v", c)
	}
	got := adv.all()
	if len(got) == 0 {
		t.Fatal("the advisor's request did not reach KARYA_ADVISOR_MODEL")
	}
	q := got[0].lastUser()
	for _, s := range []string{"<transcript>", "DELEGATE this please", "CHILD-OK", "TRANSCRIPT-PROBE-77", "ADVISOR-Q-58"} {
		if !strings.Contains(q, s) {
			t.Fatalf("advisor request lacks %q:\n%s", s, q)
		}
	}
	if len(main.where(func(c apiCall) bool { return strings.Contains(c.lastUser(), "ADVISOR-Q-58") })) != 0 {
		t.Fatal("the advisor ran on the turn's model")
	}
	if b := string(got[0].Raw); !strings.Contains(b, `"model":"big"`) {
		t.Fatalf("advisor request names the wrong model: %.200s", b)
	}
}

// 11. --worktree is a terminal-UI flag (-p rejects it), so this drives the
// same core/worktree.Create the TUI calls, then runs a -p session inside the
// new worktree: the session works on the worktree's branch and files, the
// repo is untouched, and the worktree reports the change and removes cleanly.
func TestSessionInWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	api := newFakeAPI(t, "openai", echoThenDone(toolCall{"bash", map[string]any{"command": "git rev-parse --abbrev-ref HEAD && echo wt > note.txt"}}))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	t.Setenv("KARYA_RUNTIME_DIR", e.runtime) // the worktree registry lives there
	t.Setenv("HOME", e.home)
	gitcfg := filepath.Join(t.TempDir(), "gitconfig")
	writeFile(t, gitcfg, "[user]\n\tname = e2e\n\temail = e2e@example.invalid\n[commit]\n\tgpgsign = false\n")
	t.Setenv("GIT_CONFIG_GLOBAL", gitcfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := filepath.Join(folder(t), "proj")
	writeFile(t, filepath.Join(repo, "README"), "hi\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "README"}, {"commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	ctx := context.Background()
	w, err := worktree.Create(ctx, repo, "feat-e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Remove(context.Background(), true) })

	r := e.runJSON(w.Path, "fake/m1", nil, "--bypass", "where am I")
	mustOK(t, r)
	if c := findCall(t, r, "feat-e2e"); c.IsError {
		t.Fatalf("bash in the worktree: %+v", c)
	}
	if !exists(filepath.Join(w.Path, "note.txt")) || exists(filepath.Join(repo, "note.txt")) {
		t.Fatal("the session did not work in the worktree")
	}
	if ch, err := w.Check(ctx); err != nil || !ch.Lost() {
		t.Fatalf("the worktree's change is not reported: %+v %v", ch, err)
	}
	e.stopServer(w.Path)
	if err := w.Remove(ctx, true); err != nil {
		t.Fatal(err)
	}
	if exists(w.Path) {
		t.Fatal("worktree directory still there")
	}
}

// acpClient drives `karya acp` as an editor would; it allows every
// permission request.
type acpClient struct {
	t       *testing.T
	in      io.WriteCloser
	msgs    chan map[string]any
	updates []map[string]any // session/update params seen so far
	asked   int
}

func (e *env) startACP(extra ...string) *acpClient {
	t := e.t
	cmd := exec.Command(e.bin, "acp")
	cmd.Env = append(append([]string{}, e.vars...), extra...)
	in, _ := cmd.StdinPipe()
	outp, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &acpClient{t: t, in: in, msgs: make(chan map[string]any, 256)}
	t.Cleanup(func() { in.Close(); cmd.Process.Kill(); cmd.Wait() })
	go func() {
		sc := bufio.NewScanner(outp)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				c.msgs <- m
			}
		}
		close(c.msgs)
	}()
	return c
}

func (c *acpClient) send(v map[string]any) {
	v["jsonrpc"] = "2.0"
	b, _ := json.Marshal(v)
	c.in.Write(append(b, '\n'))
}

// call sends a request and waits for its reply, answering permission
// requests and keeping session updates on the way.
func (c *acpClient) call(id int, method string, params map[string]any) map[string]any {
	c.t.Helper()
	r, err := c.try(id, method, params)
	if err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
	return r
}

// try is call, returning an error reply instead of failing.
func (c *acpClient) try(id int, method string, params map[string]any) (map[string]any, any) {
	c.t.Helper()
	c.send(map[string]any{"id": id, "method": method, "params": params})
	deadline := time.After(60 * time.Second)
	for {
		select {
		case m, ok := <-c.msgs:
			if !ok {
				c.t.Fatal("karya acp exited")
			}
			switch m["method"] {
			case "session/update":
				p, _ := m["params"].(map[string]any)
				c.updates = append(c.updates, p)
				continue
			case "session/request_permission":
				c.asked++
				p, _ := m["params"].(map[string]any)
				opts, _ := p["options"].([]any)
				pick := ""
				for _, o := range opts {
					om, _ := o.(map[string]any)
					if om["kind"] == "allow_once" {
						pick, _ = om["optionId"].(string)
					}
				}
				c.send(map[string]any{"id": m["id"], "result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": pick}}})
				continue
			}
			if v, _ := m["id"].(float64); int(v) == id && m["method"] == nil {
				r, _ := m["result"].(map[string]any)
				return r, m["error"]
			}
		case <-deadline:
			c.t.Fatalf("no reply to %s", method)
		}
	}
}

// The same command through `karya acp`: the editor is told about it, the
// prompt "/shout ..." is expanded by the server, the allowed call runs after
// the editor's approval and the other is refused without asking.
func TestACPSlashCommand(t *testing.T) {
	api := newFakeAPI(t, "openai", echoThenDone(
		toolCall{"bash", map[string]any{"command": "echo acp-allowed"}},
		toolCall{"bash", map[string]any{"command": "touch pwned"}},
	))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, ".karya", "commands", "shout.md"),
		"---\ndescription: echo things\nargument-hint: <words>\nallowed-tools: Bash(echo *)\n---\nPlease echo this: $ARGUMENTS\n")
	t.Cleanup(func() { e.stopServer(dir) })
	c := e.startACP("KARYA_MODEL=fake/m1")
	c.call(1, "initialize", map[string]any{"protocolVersion": 1})
	var sid string
	for id := 2; sid == ""; id++ { // a fresh binary's first server can be slow to come up
		r, err := c.try(id, "session/new", map[string]any{"cwd": dir, "mcpServers": []any{}})
		if err != nil && (id > 3 || !strings.Contains(fmt.Sprint(err), "not ready")) {
			t.Fatalf("session/new: %v", err)
		}
		sid, _ = r["sessionId"].(string)
	}
	res := c.call(10, "session/prompt", map[string]any{"sessionId": sid, "prompt": []any{
		map[string]any{"type": "text", "text": "/shout over the wire"}}})
	if res["stopReason"] != "end_turn" {
		t.Fatalf("prompt result %v", res)
	}
	advertised, allowed, refused := false, false, false
	for _, u := range c.updates {
		up, _ := u["update"].(map[string]any)
		b, _ := json.Marshal(up)
		s := string(b)
		switch {
		case up["sessionUpdate"] == "available_commands_update" && strings.Contains(s, `"name":"shout"`):
			advertised = true
		case strings.Contains(s, "acp-allowed") && up["status"] == "completed":
			allowed = true
		case strings.Contains(s, "Not allowed: /shout"):
			refused = true
		}
	}
	if !advertised || !allowed || !refused {
		t.Fatalf("advertised=%v allowed=%v refused=%v; updates: %v", advertised, allowed, refused, c.updates)
	}
	if got := api.all()[0].lastUser(); !strings.Contains(got, "Please echo this: over the wire") {
		t.Fatalf("model got %q", got)
	}
	if exists(filepath.Join(dir, "pwned")) {
		t.Fatal("a tool outside allowed-tools ran")
	}
	if c.asked != 1 {
		t.Fatalf("%d permission requests, want 1 (the allowed echo only)", c.asked)
	}
}
