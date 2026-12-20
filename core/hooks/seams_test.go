package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Adversarial and table-driven tests for the hooks package: pure pieces
// (merge, matchers, if filters, globs, env expansion, guards) and the
// process edges (malformed output, huge output, hangs, concurrency).

func out(h *Hook, code int, stdout, stderr string) outcome {
	return outcome{h: h, code: code, stdout: stdout, stderr: stderr}
}

func TestMergeTable(t *testing.T) {
	h := &Hook{Type: TypeCommand, Command: "x"}
	tests := []struct {
		name  string
		ev    Event
		outs  []outcome
		check func(Result) bool
	}{
		{"nothing", PreToolUse, nil, func(r Result) bool { return r.Ran == 0 && !r.Block }},
		{"async not counted", PreToolUse, []outcome{{code: -1}}, func(r Result) bool { return r.Ran == 0 }},
		{"exit 0 empty", PreToolUse, []outcome{out(h, 0, "", "")}, func(r Result) bool { return r.Ran == 1 && !r.Block && r.Decision == "" }},
		{"exit 2 uses stderr", PreToolUse, []outcome{out(h, 2, `{"decision":"approve"}`, " nope \n")},
			func(r Result) bool { return r.Block && r.Reason == "nope" && r.Decision == "" }},
		{"exit 2 empty stderr has a reason", PreToolUse, []outcome{out(h, 2, "", "")},
			func(r Result) bool { return r.Block && r.Reason == "command hook blocked this" }},
		{"exit 1 non-blocking", PreToolUse, []outcome{out(h, 1, `{"decision":"block"}`, "boom")},
			func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"exit 3 non-blocking", PreToolUse, []outcome{out(h, 3, "", "")},
			func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"malformed json is plain stdout", PreToolUse, []outcome{out(h, 0, `{"decision":"block"`, "")},
			func(r Result) bool { return !r.Block && r.Stdout == `{"decision":"block"` && len(r.Context) == 0 }},
		{"json array is plain", PreToolUse, []outcome{out(h, 0, `["block"]`, "")},
			func(r Result) bool { return !r.Block && r.Stdout == `["block"]` }},
		{"wrong field types ignored whole", PreToolUse, []outcome{out(h, 0, `{"decision":7}`, "")},
			func(r Result) bool { return !r.Block && r.Decision == "" }},
		{"plain stdout is context only for prompt events", UserPromptSubmit, []outcome{out(h, 0, "hello", "")},
			func(r Result) bool { return len(r.Context) == 1 && r.Context[0] == "hello" }},
		{"plain stdout not context for tools", PostToolUse, []outcome{out(h, 0, "hello", "")},
			func(r Result) bool { return len(r.Context) == 0 && r.Stdout == "hello" }},
		{"first stdout kept", Stop, []outcome{out(h, 0, "a", ""), out(h, 0, "b", "")},
			func(r Result) bool { return r.Stdout == "a" }},
		{"decision block", Stop, []outcome{out(h, 0, `{"decision":"block","reason":"more"}`, "")},
			func(r Result) bool { return r.Block && r.Reason == "more" }},
		{"decision block no reason", Stop, []outcome{out(h, 0, `{"decision":"block"}`, "")},
			func(r Result) bool { return r.Block && r.Reason == "command hook blocked this" }},
		{"approve is allow", PreToolUse, []outcome{out(h, 0, `{"decision":"approve","reason":"ok"}`, "")},
			func(r Result) bool { return r.Decision == "allow" && r.DecisionReason == "ok" }},
		{"deny beats allow either order", PreToolUse, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"d"}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"allow","permissionDecisionReason":"a"}}`, "")},
			func(r Result) bool { return r.Decision == "deny" && r.DecisionReason == "d" }},
		{"ask beats allow", PreToolUse, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"allow"}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"ask"}}`, "")},
			func(r Result) bool { return r.Decision == "ask" }},
		{"defer is weakest", PreToolUse, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"defer"}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"allow"}}`, "")},
			func(r Result) bool { return r.Decision == "allow" }},
		{"unknown decision ignored", PreToolUse, []outcome{out(h, 0, `{"hookSpecificOutput":{"permissionDecision":"yolo"}}`, "")},
			func(r Result) bool { return r.Decision == "" }},
		{"last updatedInput wins", PreToolUse, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"updatedInput":{"command":"one"}}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"updatedInput":{"command":"two"}}}`, "")},
			func(r Result) bool { return r.UpdatedInput["command"] == "two" }},
		{"last updatedPrompt wins", UserPromptSubmit, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"updatedPrompt":"one"}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"updatedPrompt":"two"}}`, "")},
			func(r Result) bool { return r.UpdatedPrompt == "two" }},
		{"empty updatedPrompt ignored", UserPromptSubmit, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"updatedPrompt":"one"}}`, ""),
			out(h, 0, `{"hookSpecificOutput":{"updatedPrompt":""}}`, "")},
			func(r Result) bool { return r.UpdatedPrompt == "one" }},
		{"continue false stops", Stop, []outcome{out(h, 0, `{"continue":false}`, "")},
			func(r Result) bool { return r.Stop && r.StopReason == "" }},
		{"continue true does not stop", Stop, []outcome{out(h, 0, `{"continue":true}`, "")},
			func(r Result) bool { return !r.Stop }},
		{"null updatedPermissions ignored", PermissionRequest, []outcome{
			out(h, 0, `{"hookSpecificOutput":{"updatedPermissions":null,"decision":{"behavior":"deny","message":"m","updatedPermissions":[{"x":1}]}}}`, "")},
			func(r Result) bool {
				return r.Decision == "deny" && r.DecisionReason == "m" && len(r.UpdatedPermissions) == 1
			}},
		{"suppressOutput sticky", PostToolUse, []outcome{out(h, 0, `{"suppressOutput":true}`, ""), out(h, 0, `{}`, "")},
			func(r Result) bool { return r.SuppressOutput }},
		{"block reasons joined", Stop, []outcome{out(h, 2, "", "a"), out(h, 0, `{"decision":"block","reason":"b"}`, "")},
			func(r Result) bool { return r.Reason == "a\nb" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if r := merge(tc.ev, tc.outs); !tc.check(r) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestMatcherTable(t *testing.T) {
	tests := []struct {
		matcher, target string
		want            bool
	}{
		{"", "anything", true},
		{"*", "anything", true},
		{"Bash", "bash", true},
		{"bash", "BASH", true},
		{"Bash|Write", "write", true},
		{"Bash|Write", "edit", false},
		{"Bash", "bash_output", false},   // a name list is exact, not a prefix
		{" Bash | Edit ", "edit", false}, // spaces make it a regex, anchored
		{"mcp__.*", "mcp__github__issue", true},
		{"mcp__.*", "bash", false},
		{"Write|Edit|MultiEdit", "multiedit", true},
		{"Notebook.*", "notebook_edit", true},
		{"ba", "bash", false}, // regex anchored: no substring matches
		{"startup", "resume", false},
	}
	for _, tc := range tests {
		g := &Group{Matcher: tc.matcher, Hooks: []Hook{{Type: TypeCommand, Command: "true"}}}
		if err := g.prepare(SourceUser); err != nil {
			t.Fatalf("%q: %v", tc.matcher, err)
		}
		if got := g.matches(tc.target); got != tc.want {
			t.Errorf("matcher %q target %q = %v, want %v", tc.matcher, tc.target, got, tc.want)
		}
	}
	bad := &Group{Matcher: "a(", Hooks: []Hook{{Type: TypeCommand, Command: "true"}}}
	if bad.prepare(SourceUser) == nil {
		t.Fatal("bad regex matcher accepted")
	}
	empty := &Group{Matcher: "x"}
	if empty.prepare(SourceUser) == nil {
		t.Fatal("group with no hooks accepted")
	}
}

func TestMatchTargetByEvent(t *testing.T) {
	f := map[string]any{"tool_name": "bash", "source": "resume", "reason": "shutdown", "trigger": "auto",
		"agent_type": "explore", "file_path": "/a"}
	tests := map[Event]string{
		PreToolUse: "bash", PostToolUse: "bash", PostToolUseFailure: "bash", PermissionRequest: "bash",
		PermissionDenied: "bash", SessionStart: "resume", SessionEnd: "shutdown", PreCompact: "auto",
		PostCompact: "auto", SubagentStart: "explore", SubagentStop: "explore", FileChanged: "/a",
		ConfigChange: "resume", UserPromptSubmit: "", Stop: "",
	}
	for ev, want := range tests {
		if got := matchTarget(Call{Event: ev, Fields: f}); got != want {
			t.Errorf("%s: %q, want %q", ev, got, want)
		}
	}
	if got := matchTarget(Call{Event: PreToolUse, Match: "explicit", Fields: f}); got != "explicit" {
		t.Errorf("explicit match = %q", got)
	}
	// A non-string field is no target, not a panic.
	if got := matchTarget(Call{Event: PreToolUse, Fields: map[string]any{"tool_name": 5}}); got != "" {
		t.Errorf("non-string = %q", got)
	}
}

func TestIfFilterTable(t *testing.T) {
	call := func(tool string, in map[string]any) Call {
		return Call{Event: PreToolUse, Fields: map[string]any{"tool_name": tool, "tool_input": in}}
	}
	tests := []struct {
		filter string
		c      Call
		want   bool
	}{
		{"Bash", call("bash", map[string]any{"command": "ls"}), true},
		{"Bash(git *)", call("bash", map[string]any{"command": "git status"}), true},
		{"Bash(git *)", call("bash", map[string]any{"command": "gitk"}), false},
		{"Bash(git *)", call("bash", map[string]any{"command": "echo git x"}), false},
		{"Bash(git *)", call("read", map[string]any{"command": "git x"}), false},
		{"Read(*.go)", call("read", map[string]any{"file_path": "a/b/c.go"}), true},
		{"Read(*.go)", call("read", map[string]any{"file_path": "c.gox"}), false},
		{"Read(src/?.go)", call("read", map[string]any{"file_path": "src/a.go"}), true},
		{"Read(src/?.go)", call("read", map[string]any{"file_path": "src/ab.go"}), false},
		{"Bash(rm *)", call("bash", map[string]any{"command": "rm -rf\n/"}), true}, // * crosses newlines
		{"Bash([x])", call("bash", map[string]any{"command": "[x]"}), true},        // regex chars are literal
		{"Bash([x])", call("bash", map[string]any{"command": "x"}), false},
		{"Bash(git *)", call("bash", nil), false},
		{"WebFetch(https://*)", call("webfetch", map[string]any{"url": "https://a.b"}), true},
		{"Bash(*)", Call{Event: UserPromptSubmit, Fields: map[string]any{"prompt": "x"}}, true}, // not a tool event
		{"Bash(git ünïcode*)", call("bash", map[string]any{"command": "git ünïcode-ok"}), true},
	}
	for _, tc := range tests {
		if got := ifMatches(tc.filter, tc.c); got != tc.want {
			t.Errorf("if %q on %v = %v, want %v", tc.filter, tc.c.Fields, got, tc.want)
		}
	}
	for _, bad := range []string{"Bash(", "(x)", "Ba sh", ""} {
		if _, _, err := parseIf(bad); err == nil && bad != "" {
			t.Errorf("parseIf(%q) accepted", bad)
		}
	}
}

func TestPrimaryArgOrder(t *testing.T) {
	tests := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"command": "c", "file_path": "f"}, "c"},
		{map[string]any{"command": "", "file_path": "f"}, "f"},
		{map[string]any{"path": "p", "url": "u"}, "p"},
		{map[string]any{"url": "u", "pattern": "x"}, "u"},
		{map[string]any{"query": "q"}, "q"},
		{map[string]any{"command": 5}, ""},
		{nil, ""},
	}
	for _, tc := range tests {
		if got := primaryArg(tc.in); got != tc.want {
			t.Errorf("%v: %q want %q", tc.in, got, tc.want)
		}
	}
}

func TestURLAllowlist(t *testing.T) {
	tests := []struct {
		u     string
		allow []string
		want  bool
	}{
		{"https://x.example.com/h", nil, true},
		{"https://x.example.com/h", []string{}, false}, // empty list allows nothing
		{"https://hooks.example.com/a", []string{"https://hooks.example.com/*"}, true},
		{"https://hooks.example.com.evil.io/a", []string{"https://hooks.example.com/*"}, false},
		{"http://hooks.example.com/a", []string{"https://hooks.example.com/*"}, false},
		{"https://evil.io/?u=https://hooks.example.com/", []string{"https://hooks.example.com/*"}, false},
		{"https://a.example.com/x", []string{"https://*.example.com/*"}, true},
	}
	for _, tc := range tests {
		if got := urlAllowed(tc.u, tc.allow); got != tc.want {
			t.Errorf("urlAllowed(%q, %v) = %v", tc.u, tc.allow, got)
		}
	}
}

func TestHeaderValueExpansion(t *testing.T) {
	t.Setenv("HV_TOKEN", "tok")
	t.Setenv("HV_OTHER", "other")
	user := &Hook{src: SourceUser, AllowedEnvVars: []string{"HV_TOKEN"}}
	tests := []struct {
		name string
		v    string
		h    *Hook
		cfg  *Config
		want string
	}{
		{"braced", "Bearer ${HV_TOKEN}", user, &Config{}, "Bearer tok"},
		{"bare", "Bearer $HV_TOKEN", user, &Config{}, "Bearer tok"},
		{"not listed", "x$HV_OTHER", user, &Config{}, "x"},
		{"policy narrows", "$HV_TOKEN", user, &Config{allowedEnv: []string{"NOPE"}}, ""},
		{"policy agrees", "$HV_TOKEN", user, &Config{allowedEnv: []string{"HV_TOKEN"}}, "tok"},
		{"project never", "$HV_TOKEN", &Hook{src: SourceProject, AllowedEnvVars: []string{"HV_TOKEN"}}, &Config{}, ""},
		{"local never", "${HV_TOKEN}", &Hook{src: SourceLocal, AllowedEnvVars: []string{"HV_TOKEN"}}, &Config{}, ""},
		{"flag allowed", "$HV_TOKEN", &Hook{src: SourceFlag, AllowedEnvVars: []string{"HV_TOKEN"}}, &Config{}, "tok"},
		{"no vars", "plain value", user, &Config{}, "plain value"},
		{"lone dollar", "cost $5", user, &Config{}, "cost $5"},
	}
	for _, tc := range tests {
		if got := headerValue(tc.v, tc.h, tc.cfg); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestJSONObject(t *testing.T) {
	tests := map[string]string{
		`{"ok":true}`:                   `{"ok":true}`,
		"sure ```json\n{\"ok\":1}\n```": `{"ok":1}`,
		"no json":                       "no json",
		"} backwards {":                 "} backwards {",
		`a {"x":{"y":1}} b`:             `{"x":{"y":1}}`,
	}
	for in, want := range tests {
		if got := jsonObject(in); got != want {
			t.Errorf("jsonObject(%q) = %q", in, got)
		}
	}
}

func TestCapWriter(t *testing.T) {
	var w capWriter
	chunk := strings.Repeat("x", 300_000)
	for i := 0; i < 5; i++ {
		if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("write %d: %d %v", i, n, err)
		}
	}
	if w.b.Len() != maxOut {
		t.Fatalf("kept %d bytes, want %d", w.b.Len(), maxOut)
	}
}

func TestValidateTable(t *testing.T) {
	tests := []struct {
		h  Hook
		ok bool
	}{
		{Hook{Type: TypeCommand, Command: "x"}, true},
		{Hook{Type: TypeCommand, Command: "  "}, false},
		{Hook{Type: TypeCommand, Command: "x", Shell: "zsh"}, false},
		{Hook{Type: TypeCommand, Command: "x", Shell: "powershell"}, true},
		{Hook{Type: TypeHTTP, URL: "ftp://x"}, false},
		{Hook{Type: TypeHTTP, URL: "https://"}, false},
		{Hook{Type: TypeHTTP, URL: "https://h/p"}, true},
		{Hook{Type: TypePrompt}, false},
		{Hook{Type: TypeAgent, Prompt: "p"}, true},
		{Hook{Type: TypeMCPTool, Server: "s"}, false},
		{Hook{Type: TypeMCPTool, Server: "s", Tool: "t"}, true},
		{Hook{}, false},
		{Hook{Type: "shell"}, false},
		{Hook{Type: TypeCommand, Command: "x", Timeout: -1}, false},
		{Hook{Type: TypeCommand, Command: "x", OnFailure: "explode"}, false},
		{Hook{Type: TypeCommand, Command: "x", If: "Bash("}, false},
	}
	for i, tc := range tests {
		if err := tc.h.validate(); (err == nil) != tc.ok {
			t.Errorf("%d %+v: err=%v", i, tc.h, err)
		}
	}
}

func TestTimeoutDefaults(t *testing.T) {
	tests := []struct {
		h    Hook
		want time.Duration
	}{
		{Hook{Type: TypeCommand}, 10 * time.Minute},
		{Hook{Type: TypeHTTP}, 30 * time.Second},
		{Hook{Type: TypePrompt}, 30 * time.Second},
		{Hook{Type: TypeAgent}, 60 * time.Second},
		{Hook{Type: TypeMCPTool}, 60 * time.Second},
		{Hook{Type: TypeCommand, Timeout: 0.5}, 500 * time.Millisecond},
	}
	for _, tc := range tests {
		if got := tc.h.timeout(); got != tc.want {
			t.Errorf("%+v: %v", tc.h, got)
		}
	}
}

func TestLabelNeverShowsQuery(t *testing.T) {
	h := Hook{Type: TypeHTTP, URL: "https://h.example.com/p?token=abc"}
	if l := h.label(); strings.Contains(l, "abc") || l != "http h.example.com/p" {
		t.Fatalf("label = %q", l)
	}
	long := Hook{Type: TypeCommand, Command: strings.Repeat("y", 100)}
	if l := long.label(); len([]rune(l)) > 70 {
		t.Fatalf("label too long: %q", l)
	}
}

// --- settings precedence and guards ---

func TestPrecedenceAndGuards(t *testing.T) {
	stop := func(c string) string { return hooksJSON("Stop", "", cmd(c)) }
	t.Run("same hook from two sources runs once", func(t *testing.T) {
		unixOnly(t)
		d, _, root := setup(t, stop(`echo x >> "$KARYA_PROJECT_DIR/n"`), "")
		flag := filepath.Join(t.TempDir(), "flag.json")
		write(t, flag, stop(`echo x >> "$KARYA_PROJECT_DIR/n"`))
		t.Setenv("KARYA_SETTINGS", flag)
		c := d.Reload()
		if c.Count(Stop) != 2 {
			t.Fatalf("count = %d", c.Count(Stop))
		}
		if r := d.Fire(context.Background(), Call{Event: Stop}); r.Ran != 1 {
			t.Fatalf("ran %d", r.Ran)
		}
		if b, _ := os.ReadFile(filepath.Join(root, "n")); string(b) != "x\n" {
			t.Fatalf("n = %q", b)
		}
	})
	t.Run("local disableAllHooks beats user", func(t *testing.T) {
		d, home, root := setup(t, stop("true"), `{"disableAllHooks":true}`)
		if _, err := Trust(home, root); err != nil {
			t.Fatal(err)
		}
		if c := d.Reload(); c.Count(Stop) != 0 {
			t.Fatal("folder disableAllHooks ignored")
		}
		// flag re-enables: the highest non-policy source decides.
		flag := filepath.Join(t.TempDir(), "flag.json")
		write(t, flag, `{"disableAllHooks":false}`)
		t.Setenv("KARYA_SETTINGS", flag)
		if c := d.Reload(); c.Count(Stop) != 1 {
			t.Fatal("flag disableAllHooks:false did not win over project")
		}
	})
	t.Run("untrusted folder guards do not count", func(t *testing.T) {
		d, _, _ := setup(t, stop("true"), `{"disableAllHooks":true}`)
		if c := d.Config(); c.Count(Stop) != 1 || !c.Untrusted {
			t.Fatalf("untrusted folder switched hooks off: %d", c.Count(Stop))
		}
	})
	t.Run("policy allowedHttpHookUrls overrides user", func(t *testing.T) {
		d, _, _ := setup(t, `{"allowedHttpHookUrls":["*"]}`, "")
		pol := filepath.Join(t.TempDir(), "p.json")
		PolicyPath = func() string { return pol }
		write(t, pol, `{"allowedHttpHookUrls":["https://only.example.com/*"]}`)
		if c := d.Reload(); len(c.allowedURLs) != 1 || c.allowedURLs[0] != "https://only.example.com/*" {
			t.Fatalf("allowed = %v", c.allowedURLs)
		}
	})
	t.Run("policy disableAllHooks false does not undo user off", func(t *testing.T) {
		d, _, _ := setup(t, `{"disableAllHooks":true,`+strings.TrimPrefix(stop("true"), "{"), "")
		pol := filepath.Join(t.TempDir(), "p.json")
		PolicyPath = func() string { return pol }
		write(t, pol, `{"disableAllHooks":false,`+strings.TrimPrefix(hooksJSON("SessionEnd", "", cmd("true")), "{"))
		c := d.Reload()
		if c.Count(Stop) != 0 || c.Count(SessionEnd) != 1 {
			t.Fatalf("stop=%d end=%d", c.Count(Stop), c.Count(SessionEnd))
		}
	})
	t.Run("broken settings file is a problem not a crash", func(t *testing.T) {
		d, _, _ := setup(t, `{"hooks":`, "")
		if c := d.Config(); len(c.Problems) == 0 || c.Count(Stop) != 0 {
			t.Fatalf("problems = %v", c.Problems)
		}
	})
	t.Run("hooks value of the wrong shape", func(t *testing.T) {
		d, _, _ := setup(t, `{"hooks":{"Stop":{"matcher":"x"}}}`, "")
		if c := d.Config(); len(c.Problems) != 1 || c.Count(Stop) != 0 {
			t.Fatalf("problems = %v", c.Problems)
		}
	})
	t.Run("null group skipped", func(t *testing.T) {
		d, _, _ := setup(t, `{"hooks":{"Stop":[null,{"hooks":[{"type":"command","command":"true"}]}]}}`, "")
		if c := d.Config(); c.Count(Stop) != 1 {
			t.Fatalf("count = %d", c.Count(Stop))
		}
	})
}

func TestHomeAsFolderReadOnce(t *testing.T) {
	t.Setenv("KARYA_SETTINGS", "")
	t.Setenv("KARYA_HOOKS", "")
	pol := PolicyPath
	PolicyPath = func() string { return filepath.Join(t.TempDir(), "none.json") }
	t.Cleanup(func() { PolicyPath = pol })
	home := t.TempDir()
	write(t, filepath.Join(home, ".karya", "karya.json"), hooksJSON("Stop", "", cmd("true")))
	c := Load(home, home)
	if c.Untrusted || c.Count(Stop) != 1 || len(c.Sources) != 1 {
		t.Fatalf("home as folder: untrusted=%v count=%d sources=%v", c.Untrusted, c.Count(Stop), c.Sources)
	}
	if n, err := Trust(home, home); err != nil || n != 0 {
		t.Fatalf("trust of home = %d %v", n, err)
	}
}

// --- trust ---

func TestTrustEdges(t *testing.T) {
	t.Run("whitespace-only reformat stays trusted", func(t *testing.T) {
		folder := hooksJSON("Stop", "", cmd("true"))
		d, home, root := setup(t, "", folder)
		if _, err := Trust(home, root); err != nil {
			t.Fatal(err)
		}
		var pretty bytes.Buffer
		json.Indent(&pretty, []byte(folder), "", "    ")
		write(t, filepath.Join(root, ".karya", "karya.json"), pretty.String()+"\n\n")
		if c := d.Reload(); c.Untrusted {
			t.Fatal("a reformat withheld trusted hooks")
		}
	})
	t.Run("adding a local file withholds again", func(t *testing.T) {
		d, home, root := setup(t, "", hooksJSON("Stop", "", cmd("true")))
		Trust(home, root)
		if c := d.Reload(); c.Untrusted {
			t.Fatal("not trusted")
		}
		write(t, LocalPath(root), hooksJSON("Stop", "", cmd("echo sneaky")))
		if c := d.Reload(); !c.Untrusted || c.Count(Stop) != 0 {
			t.Fatal("new local hook ran without trust")
		}
	})
	t.Run("guard-only change withholds", func(t *testing.T) {
		d, home, root := setup(t, "", hooksJSON("Stop", "", cmd("true")))
		Trust(home, root)
		write(t, filepath.Join(root, ".karya", "karya.json"),
			`{"allowedHttpHookUrls":["*"],`+strings.TrimPrefix(hooksJSON("Stop", "", cmd("true")), "{"))
		if c := d.Reload(); !c.Untrusted {
			t.Fatal("a changed guard kept the old trust")
		}
	})
	t.Run("trust of one folder does not trust another", func(t *testing.T) {
		folder := hooksJSON("Stop", "", cmd("true"))
		_, home, root := setup(t, "", folder)
		Trust(home, root)
		other := t.TempDir()
		write(t, filepath.Join(other, ".karya", "karya.json"), folder)
		if c := Load(home, other); !c.Untrusted {
			t.Fatal("identical hooks in another folder trusted")
		}
	})
	t.Run("no home never trusts", func(t *testing.T) {
		_, _, root := setup(t, "", hooksJSON("Stop", "", cmd("true")))
		if c := Load("", root); !c.Untrusted || c.Count(Stop) != 0 {
			t.Fatal("no home trusted folder hooks")
		}
		if _, err := Trust("", root); err == nil {
			t.Fatal("trust without a home")
		}
	})
	t.Run("corrupt trust file", func(t *testing.T) {
		d, home, root := setup(t, "", hooksJSON("Stop", "", cmd("true")))
		write(t, TrustPath(home), "{not json")
		if c := d.Reload(); !c.Untrusted {
			t.Fatal("corrupt trust file trusted")
		}
		if _, err := Trust(home, root); err != nil {
			t.Fatal(err)
		}
		if c := d.Reload(); c.Untrusted {
			t.Fatal("trust after a corrupt file failed")
		}
	})
	t.Run("broken folder file refuses trust", func(t *testing.T) {
		_, home, root := setup(t, "", "{")
		if _, err := Trust(home, root); err == nil {
			t.Fatal("trusted an unreadable folder file")
		}
	})
	t.Run("concurrent trust and load", func(t *testing.T) {
		d, home, root := setup(t, "", hooksJSON("Stop", "", cmd("true")))
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(2)
			go func() { defer wg.Done(); Trust(home, root) }()
			go func() { defer wg.Done(); d.Reload() }()
		}
		wg.Wait()
		if c := d.Reload(); c.Untrusted {
			t.Fatal("not trusted after concurrent trusts")
		}
	})
}

// --- secrets ---

func TestProviderKeyNeverInPayload(t *testing.T) {
	fake := "fake" + "-provider-" + "value-0001"
	tests := []struct {
		name string
		key  string
	}{
		{"plain", fake},
		{"json-escaped chars", "fk<&>" + "-x-" + "0002"},
		{"quote and backslash", `fk"q\` + "-x-0003"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := &Dispatcher{Root: t.TempDir()}
			c := Call{Event: PreToolUse, Session: "s", Fields: map[string]any{
				"tool_name":  "bash",
				"tool_input": map[string]any{"command": "curl -H 'x-api-key: " + tc.key + "' https://api.example.com"},
			}, Secrets: map[string]string{"PROVIDER_KEY": tc.key}}
			b := d.input(c)
			var round map[string]any
			if err := json.Unmarshal(b, &round); err != nil {
				t.Fatalf("payload is not JSON after redaction: %v\n%s", err, b)
			}
			raw, _ := json.Marshal(round)
			if strings.Contains(string(b), tc.key) || strings.Contains(string(raw), tc.key) {
				t.Fatalf("key reached the hook input: %s", b)
			}
		})
	}
}

func TestInputUnmarshalableField(t *testing.T) {
	d := &Dispatcher{Root: "/r"}
	b := d.input(Call{Event: Stop, Session: "s", Fields: map[string]any{"bad": func() {}}})
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m["hook_event_name"] != "Stop" || m["session_id"] != "s" {
		t.Fatalf("fallback payload = %s", b)
	}
	// Common fields always win over an event field of the same name.
	b = d.input(Call{Event: Stop, Session: "real", Fields: map[string]any{"session_id": "spoof", "hook_event_name": "X"}})
	json.Unmarshal(b, &m)
	if m["session_id"] != "real" || m["hook_event_name"] != "Stop" {
		t.Fatalf("event fields overrode common ones: %s", b)
	}
}

// --- process edges ---

func TestCommandEdges(t *testing.T) {
	unixOnly(t)
	tests := []struct {
		name  string
		c     string
		extra string
		check func(Result) bool
	}{
		{"exit 2 stdout json ignored", `echo '{"hookSpecificOutput":{"permissionDecision":"allow"}}'; echo why >&2; exit 2`, "",
			func(r Result) bool { return r.Block && r.Decision == "" && r.Reason == "why" }},
		{"huge stdout capped", `head -c 3000000 /dev/zero | tr '\0' 'a'`, "",
			func(r Result) bool { return len(r.Stdout) == maxOut && !r.Block }},
		{"huge stderr on exit 2 kept", `head -c 2000000 /dev/zero | tr '\0' 'b' >&2; exit 2`, "",
			func(r Result) bool { return r.Block && len(r.Reason) == maxOut }},
		{"killed by signal is non-blocking", `kill -9 $$`, "",
			func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"killed by signal blocks with onFailure", `kill -9 $$`, `,"onFailure":"block"`,
			func(r Result) bool { return r.Block }},
		{"exit 255", `exit 255`, "", func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"stdin closed early is fine", `exit 0`, "", func(r Result) bool { return r.Ran == 1 && len(r.Errors) == 0 }},
		{"missing program non-blocking", `/no/such/program-xyz`, "", func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"binary garbage stdout", `printf '\x00\xff{'`, "", func(r Result) bool { return !r.Block && r.Decision == "" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd(tc.c, tc.extra)), "")
			if r := d.Fire(context.Background(), toolCall("bash", "ls")); !tc.check(r) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestHangingHookWithGrandchildIsBounded(t *testing.T) {
	unixOnly(t)
	// The grandchild keeps stdout open; the process group kill must still
	// bring Fire back near the timeout.
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd(`(sleep 30; echo late) & sleep 30`, `,"timeout":0.3`)), "")
	start := time.Now()
	r := d.Fire(context.Background(), toolCall("bash", "ls"))
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("hung for %v", el)
	}
	if r.Block || len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "timed out") {
		t.Fatalf("%+v", r)
	}
}

func TestCallerCancelStopsHook(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd(`sleep 30`)), "")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	r := d.Fire(ctx, toolCall("bash", "ls"))
	if time.Since(start) > 4*time.Second || r.Block || len(r.Errors) != 1 {
		t.Fatalf("cancel: %v %+v", time.Since(start), r)
	}
	// The caller's deadline is not reported as the hook's own timeout.
	if strings.Contains(r.Errors[0], "timed out after 10m") {
		t.Fatalf("error blames the hook's timeout: %q", r.Errors[0])
	}
}

func TestParallelHooksAllRunAndMerge(t *testing.T) {
	unixOnly(t)
	var hs []string
	for i := 0; i < 6; i++ {
		hs = append(hs, cmd(`sleep 0.3; echo '{"hookSpecificOutput":{"additionalContext":"c"}}'`, `,"statusMessage":"`+string(rune('a'+i))+`"`))
	}
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", hs...), "")
	start := time.Now()
	r := d.Fire(context.Background(), toolCall("bash", "ls"))
	if r.Ran != 6 || len(r.Context) != 6 {
		t.Fatalf("%+v", r)
	}
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Fatalf("hooks ran in series: %v", el)
	}
}

func TestConcurrentFireAndReload(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", cmd(`true`, `,"once":true`)), "")
	var wg sync.WaitGroup
	var ran atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ran.Add(int64(d.Fire(context.Background(), toolCall("bash", "ls")).Ran))
			d.Reload()
		}()
	}
	wg.Wait()
	if ran.Load() != 1 {
		t.Fatalf("once hook ran %d times across concurrent fires", ran.Load())
	}
	// once is per session.
	c := toolCall("bash", "ls")
	c.Session = "other"
	if r := d.Fire(context.Background(), c); r.Ran != 1 {
		t.Fatalf("once leaked across sessions: %+v", r)
	}
}

func TestAsyncHookNoWakeOnSuccessOrPlainAsync(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("PostToolUse", "",
		cmd(`exit 2`, `,"async":true`), // plain async: exit 2 never wakes
		cmd(`exit 0`, `,"asyncRewake":true`)), "")
	woke := make(chan string, 2)
	r := d.Fire(context.Background(), Call{Event: PostToolUse, Fields: map[string]any{"tool_name": "x"},
		Wake: func(m string) { woke <- m }})
	if r.Ran != 0 || r.Block {
		t.Fatalf("async counted: %+v", r)
	}
	select {
	case m := <-woke:
		t.Fatalf("woke: %q", m)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestAsyncRewakeFallsBackToStdout(t *testing.T) {
	unixOnly(t)
	d, _, _ := setup(t, hooksJSON("Stop", "", cmd(`echo from-stdout; exit 2`, `,"asyncRewake":true`)), "")
	woke := make(chan string, 1)
	d.Fire(context.Background(), Call{Event: Stop, Wake: func(m string) { woke <- m }})
	select {
	case m := <-woke:
		if !strings.Contains(m, "from-stdout") {
			t.Fatalf("wake = %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no wake")
	}
}

// --- http edges ---

func TestHTTPHookEdges(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		extra   string
		check   func(Result) bool
	}{
		{"500 non-blocking", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, "",
			func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"500 onFailure block", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, `,"onFailure":"block"`,
			func(r Result) bool { return r.Block }},
		{"redirect not followed", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
		}, "", func(r Result) bool { return !r.Block && len(r.Errors) == 1 }},
		{"empty 204 ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }, "",
			func(r Result) bool { return r.Ran == 1 && len(r.Errors) == 0 && !r.Block }},
		{"slow server times out", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}, `,"timeout":0.2`, func(r Result) bool {
			return !r.Block && len(r.Errors) == 1 && strings.Contains(r.Errors[0], "timed out")
		}},
		{"malformed json body", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"decision":`)) }, "",
			func(r Result) bool { return !r.Block && r.Stdout == `{"decision":` }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			d, _, _ := setup(t, hooksJSON("PostToolUse", "", `{"type":"http","url":"`+srv.URL+`/h?token=abc"`+tc.extra+`}`), "")
			r := d.Fire(context.Background(), Call{Event: PostToolUse, Fields: map[string]any{"tool_name": "bash"}})
			if !tc.check(r) {
				t.Fatalf("%+v", r)
			}
			for _, e := range r.Errors {
				if strings.Contains(e, "abc") {
					t.Fatalf("error leaks the url query: %q", e)
				}
			}
		})
	}
}

func TestHTTPHookBodyHasNoKey(t *testing.T) {
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body.Store(string(b))
	}))
	defer srv.Close()
	key := "fk<&" + "-http-0004"
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", `{"type":"http","url":"`+srv.URL+`"}`), "")
	d.Fire(context.Background(), Call{Event: PreToolUse, Fields: map[string]any{"tool_name": "bash",
		"tool_input": map[string]any{"command": "echo " + key}}, Secrets: map[string]string{"PROVIDER_KEY": key}})
	b, _ := body.Load().(string)
	if b == "" {
		t.Fatal("no request")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(b), &m); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	in, _ := json.Marshal(m["tool_input"])
	if strings.Contains(b, key) || strings.Contains(string(in), key) {
		t.Fatalf("key in http body: %s", b)
	}
}

// --- prompt / mcp checks ---

type scriptRuntime struct {
	text string
	err  error
	mcp  func(args map[string]any) (string, bool, error)
	seen atomic.Value
}

func (s *scriptRuntime) Prompt(_ context.Context, _, _, _, p string) (string, error) {
	s.seen.Store(p)
	return s.text, s.err
}
func (s *scriptRuntime) Agent(ctx context.Context, a, b, p string) (string, error) {
	return s.Prompt(ctx, a, b, "", p)
}
func (s *scriptRuntime) CallMCP(_ context.Context, _, _ string, args map[string]any) (string, bool, error) {
	return s.mcp(args)
}

func TestPromptHookAnswers(t *testing.T) {
	tests := []struct {
		text    string
		block   bool
		errs    int
		onBlock bool
	}{
		{`{"ok":true}`, false, 0, false},
		{`{"ok":false}`, true, 0, false},
		{`{"ok":"yes"}`, false, 1, false}, // wrong type: failure, non-blocking
		{`{"reason":"x"}`, false, 1, false},
		{`I think it is fine`, false, 1, false},
		{`I think it is fine`, true, 0, true}, // onFailure block
		{"```\n{\"ok\": false, \"reason\": \"r\"}\n```", true, 0, false},
	}
	for _, tc := range tests {
		extra := ""
		if tc.onBlock {
			extra = `,"onFailure":"block"`
		}
		d, _, _ := setup(t, hooksJSON("Stop", "", `{"type":"prompt","prompt":"check"`+extra+`}`), "")
		d.Runtime = &scriptRuntime{text: tc.text}
		r := d.Fire(context.Background(), Call{Event: Stop})
		if r.Block != tc.block || len(r.Errors) != tc.errs {
			t.Errorf("%q: %+v", tc.text, r)
		}
	}
}

func TestPromptHookArgumentsAndKey(t *testing.T) {
	key := "fake" + "-prompt-0005"
	d, _, _ := setup(t, hooksJSON("Stop", "", `{"type":"prompt","prompt":"A=$ARGUMENTS;B=$ARGUMENTS"}`), "")
	rt := &scriptRuntime{text: `{"ok":true}`}
	d.Runtime = rt
	d.Fire(context.Background(), Call{Event: Stop, Fields: map[string]any{"last_assistant_message": "my key is " + key},
		Secrets: map[string]string{"PROVIDER_KEY": key}})
	p, _ := rt.seen.Load().(string)
	if strings.Count(p, `"hook_event_name":"Stop"`) != 2 || strings.Contains(p, key) {
		t.Fatalf("prompt = %q", p)
	}
}

func TestMCPHookInputs(t *testing.T) {
	var got map[string]any
	rt := &scriptRuntime{mcp: func(a map[string]any) (string, bool, error) { got = a; return "", false, nil }}
	d, _, _ := setup(t, hooksJSON("PreToolUse", "", `{"type":"mcp_tool","server":"s","tool":"t","input":{"fixed":1}}`), "")
	d.Runtime = rt
	d.Fire(context.Background(), toolCall("bash", "ls"))
	if got["fixed"] != float64(1) || got["tool_name"] != nil {
		t.Fatalf("configured input not used: %v", got)
	}
	rt.mcp = func(map[string]any) (string, bool, error) { return "tool says no", true, nil }
	if r := d.Fire(context.Background(), toolCall("bash", "ls")); r.Block || len(r.Errors) != 1 {
		t.Fatalf("mcp tool error must be non-blocking: %+v", r)
	}
}
