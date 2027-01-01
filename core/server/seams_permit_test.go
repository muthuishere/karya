package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Permission gate: the two modes (default, bypass) and the yes / always /
// no answers; web_fetch domain grants; the ACP permission bridge.

func TestPermitModesAndAnswers(t *testing.T) {
	write := tn.BeforeToolEvent{ID: "1", Name: "write", Args: map[string]any{"path": "x"}}
	ro := tn.BeforeToolEvent{ID: "2", Name: "read", Args: map[string]any{"path": "x"}, Hints: &tn.ToolHints{ReadOnly: true}}
	tests := []struct {
		name    string
		mode    string
		ev      tn.BeforeToolEvent
		answer  tn.Answer
		err     error
		asks    int
		denied  bool
		wantErr bool
	}{
		{"bypass never asks", ModeBypass, write, tn.Answer{}, nil, 0, false, false},
		{"default read-only never asks", ModeDefault, ro, tn.Answer{}, nil, 0, false, false},
		{"default yes", ModeDefault, write, tn.Answer{Ok: true, Data: map[string]any{"value": AllowOnce}}, nil, 1, false, false},
		{"default always", ModeDefault, write, tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}, nil, 1, false, false},
		{"default no", ModeDefault, write, tn.Answer{Ok: false, Data: map[string]any{"value": Deny}}, nil, 1, true, false},
		{"default cancelled", ModeDefault, write, tn.Answer{}, errors.New("turn cancelled"), 1, false, true},
		{"empty mode is default", "", write, tn.Answer{Ok: false}, nil, 1, true, false},
		{"tool with destructive hint asks", ModeDefault, tn.BeforeToolEvent{ID: "3", Name: "x", Hints: &tn.ToolHints{Destructive: true}},
			tn.Answer{Ok: true}, nil, 1, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := &Toolnexus{}
			asks := 0
			var req tn.Request
			gate := e.permitHook("s", tc.mode, func(r tn.Request) (tn.Answer, error) {
				asks++
				req = r
				return tc.answer, tc.err
			})
			if tc.mode == ModeBypass {
				if gate != nil {
					t.Fatal("bypass has a gate")
				}
				return
			}
			ov, err := gate(context.Background(), tc.ev)
			if (err != nil) != tc.wantErr || asks != tc.asks {
				t.Fatalf("err=%v asks=%d", err, asks)
			}
			if got := ov != nil && ov.Result != nil && ov.Result.IsError; got != tc.denied {
				t.Fatalf("denied=%v %+v", got, ov)
			}
			if tc.denied && !strings.Contains(ov.Result.Output, "Do not retry") {
				t.Fatalf("denial text: %q", ov.Result.Output)
			}
			if asks == 1 {
				opts, _ := req.Data["options"].([]any)
				if len(opts) != 3 || req.Kind != "approval" || req.ID != "perm-"+tc.ev.ID {
					t.Fatalf("request = %+v", req)
				}
			}
		})
	}
	if (&Toolnexus{}).permitHook("s", ModeDefault, nil) != nil {
		t.Fatal("no ask bridge must mean no gate (nothing to ask)")
	}
}

func TestAlwaysIsPerSessionAndTool(t *testing.T) {
	e := &Toolnexus{}
	asks := map[string]int{}
	gateFor := func(session string, value string) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		return e.permitHook(session, ModeDefault, func(r tn.Request) (tn.Answer, error) {
			asks[session+"/"+r.Data["tool"].(string)]++
			return tn.Answer{Ok: true, Data: map[string]any{"value": value}}, nil
		})
	}
	ev := func(name string) tn.BeforeToolEvent { return tn.BeforeToolEvent{ID: name, Name: name} }
	a := gateFor("A", AllowAlways)
	a(context.Background(), ev("bash"))
	a(context.Background(), ev("bash"))
	a(context.Background(), ev("write")) // another tool: asks again
	b := gateFor("B", AllowOnce)
	b(context.Background(), ev("bash")) // another session: asks
	b(context.Background(), ev("bash")) // yes is not remembered
	if asks["A/bash"] != 1 || asks["A/write"] != 1 || asks["B/bash"] != 2 {
		t.Fatalf("asks = %v", asks)
	}
	// "yes" answered with an unknown value is one call only.
	c := e.permitHook("C", ModeDefault, func(tn.Request) (tn.Answer, error) {
		asks["C"]++
		return tn.Answer{Ok: true, Data: map[string]any{"value": "sure"}}, nil
	})
	c(context.Background(), ev("bash"))
	c(context.Background(), ev("bash"))
	if asks["C"] != 2 {
		t.Fatalf("unknown yes was remembered: %v", asks)
	}
}

func TestGrantsConcurrent(t *testing.T) {
	var g sessionGrants
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func(i int) { defer wg.Done(); g.grant("s", string(rune('a'+i%26))) }(i)
		go func(i int) { defer wg.Done(); g.allowed("s", string(rune('a'+i%26))) }(i)
	}
	wg.Wait()
	if !g.allowed("s", "a") || g.allowed("other", "a") {
		t.Fatal("grants")
	}
}

func TestWebFetchGrantKeys(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"https://Example.COM/a", "web_fetch(domain:example.com)"},
		{"https://www.example.com/a", "web_fetch(domain:example.com)"},
		{"https://example.com:8443/a", "web_fetch(domain:example.com:8443)"},
		{"https://example.com:443/a", "web_fetch(domain:example.com)"},
		{"https://user@evil.example.org/", "web_fetch(domain:evil.example.org)"},
		{"https://good.example.com.evil.io/", "web_fetch(domain:good.example.com.evil.io)"},
		{"https://[::1]:8080/x", "web_fetch(domain:[::1]:8080)"},
		{"  https://padded.example.com  ", "web_fetch(domain:padded.example.com)"},
		{"not a url", "web_fetch"},
		{"", "web_fetch"},
	}
	for _, tc := range tests {
		if got := grantKey(tn.BeforeToolEvent{Name: "web_fetch", Args: map[string]any{"url": tc.url}}); got != tc.want {
			t.Errorf("grantKey(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
	if got := grantKey(tn.BeforeToolEvent{Name: "bash", Args: map[string]any{"url": "https://x.example.com"}}); got != "bash" {
		t.Errorf("non-web tool key = %q", got)
	}
}

// An "always" on one site never covers another, including look-alike
// hosts and invalid URLs answered first.
func TestWebFetchAlwaysDoesNotWiden(t *testing.T) {
	e := &Toolnexus{}
	asked := []string{}
	gate := e.permitHook("s", ModeDefault, func(r tn.Request) (tn.Answer, error) {
		asked = append(asked, r.Data["rule"].(string))
		return tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}, nil
	})
	hints := &tn.ToolHints{OpenWorld: true}
	for _, u := range []string{"not a url", "https://example.com/", "https://www.example.com/x",
		"https://example.com.evil.io/", "https://sub.example.com/", "http://pkg.go.dev/fmt", "https://pkg.go.dev.evil.io/"} {
		gate(context.Background(), tn.BeforeToolEvent{Name: "web_fetch", Hints: hints, Args: map[string]any{"url": u}})
	}
	want := []string{"web_fetch", "web_fetch(domain:example.com)", "web_fetch(domain:example.com.evil.io)",
		"web_fetch(domain:sub.example.com)", "web_fetch(domain:pkg.go.dev.evil.io)"}
	if strings.Join(asked, ",") != strings.Join(want, ",") {
		t.Fatalf("asked = %v\nwant  %v", asked, want)
	}
}

func TestPermissionRequestHookAtTheGate(t *testing.T) {
	tests := []struct {
		name   string
		out    string
		asks   int
		denied bool
		err    bool
		args   string
	}{
		{"allow skips ask", `{"hookSpecificOutput":{"decision":{"behavior":"allow"}}}`, 0, false, false, ""},
		{"deny skips ask", `{"hookSpecificOutput":{"decision":{"behavior":"deny","message":"policy"}}}`, 0, true, false, ""},
		{"permissionDecision deny", `{"hookSpecificOutput":{"permissionDecision":"deny"}}`, 0, true, false, ""},
		{"ask falls to user", `{"hookSpecificOutput":{"permissionDecision":"ask"}}`, 1, false, false, ""},
		{"no answer falls to user", `{}`, 1, false, false, ""},
		{"continue false ends", `{"continue":false,"stopReason":"halt"}`, 0, false, true, ""},
		{"allow with rewrite", `{"hookSpecificOutput":{"decision":{"behavior":"allow","updatedInput":{"path":"y"}}}}`, 0, false, false, "y"},
		{"malformed falls to user", `{"hookSpecificOutput":`, 1, false, false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := hookEngine(t, echoHook("PermissionRequest", "", tc.out))
			asks := 0
			gate := e.permitHook("s", ModeDefault, func(tn.Request) (tn.Answer, error) {
				asks++
				return tn.Answer{Ok: true}, nil
			})
			ov, err := gate(context.Background(), tn.BeforeToolEvent{ID: "p", Name: "write", Args: map[string]any{"path": "x"}})
			if (err != nil) != tc.err || asks != tc.asks {
				t.Fatalf("err=%v asks=%d", err, asks)
			}
			if got := ov != nil && ov.Result != nil && ov.Result.IsError; got != tc.denied {
				t.Fatalf("denied=%v %+v", got, ov)
			}
			if tc.args != "" && (ov == nil || ov.Args["path"] != tc.args) {
				t.Fatalf("rewrite: %+v", ov)
			}
		})
	}
}

// A hook's "always"-style answer is never stored as a grant: only the user's.
func TestPermissionRequestAllowIsNotRemembered(t *testing.T) {
	e := hookEngine(t, echoHook("PermissionRequest", "", `{"hookSpecificOutput":{"decision":{"behavior":"allow"}}}`))
	gate := e.permitHook("s", ModeDefault, func(tn.Request) (tn.Answer, error) { return tn.Answer{Ok: true}, nil })
	gate(context.Background(), tn.BeforeToolEvent{ID: "1", Name: "write"})
	if e.grants.allowed("s", "write") {
		t.Fatal("a hook's allow became a session grant")
	}
}

func TestPickOption(t *testing.T) {
	full := []acpOption{{"a1", "Allow", "allow_once"}, {"a2", "Always", "allow_always"}, {"r1", "Reject", "reject_once"}}
	tests := []struct {
		name     string
		opts     []acpOption
		prefixes []string
		want     string
	}{
		{"once first", full, []string{"allow_once", "allow"}, "a1"},
		{"always", full, []string{"allow_always"}, "a2"},
		{"only always offered", []acpOption{{"a2", "", "allow_always"}}, []string{"allow_once", "allow"}, "a2"},
		{"by id when kinds missing", []acpOption{{"Allow-Once", "", ""}, {"reject", "", ""}}, []string{"allow_once", "allow"}, "Allow-Once"},
		{"nothing matches", []acpOption{{"r", "", "reject_once"}}, []string{"allow"}, ""},
		{"empty", nil, []string{"allow"}, ""},
		{"kind beats id order", []acpOption{{"allow-by-id", "", "reject_once"}, {"k", "", "allow_once"}}, []string{"allow_once", "allow"}, "k"},
	}
	for _, tc := range tests {
		if got := pickOption(tc.opts, tc.prefixes...); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func acpReq(kind, title string, input any) json.RawMessage {
	in, _ := json.Marshal(input)
	b, _ := json.Marshal(map[string]any{
		"toolCall": map[string]any{"title": title, "kind": kind, "rawInput": json.RawMessage(in)},
		"options": []map[string]any{{"optionId": "once", "name": "Allow", "kind": "allow_once"},
			{"optionId": "always", "name": "Always", "kind": "allow_always"},
			{"optionId": "no", "name": "Reject", "kind": "reject_once"}},
	})
	return b
}

func TestACPPermissionBridge(t *testing.T) {
	type step struct {
		mode    string
		kind    string
		answer  *tn.Answer // nil: no ask bridge
		wantID  string
		wantAsk bool
	}
	yes := &tn.Answer{Ok: true, Data: map[string]any{"value": AllowOnce}}
	always := &tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}
	no := &tn.Answer{Ok: false}
	tests := []struct {
		name  string
		steps []step
	}{
		{"bypass allows without asking", []step{{ModeBypass, "execute", nil, "once", false}}},
		{"default with nobody to ask rejects", []step{{ModeDefault, "execute", nil, "", false}}},
		{"yes is one call", []step{{ModeDefault, "execute", yes, "once", true}, {ModeDefault, "execute", yes, "once", true}}},
		{"no rejects", []step{{ModeDefault, "edit", no, "", true}}},
		{"always remembered per kind", []step{
			{ModeDefault, "execute", always, "always", true},
			{ModeDefault, "execute", nil, "once", false}, // granted: no ask even without a bridge
			{ModeDefault, "edit", no, "", true},          // another kind asks
		}},
		{"always without a kind is not remembered", []step{
			{ModeDefault, "", always, "always", true},
			{ModeDefault, "", no, "", true},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := &Toolnexus{}
			sc := &sessClient{p: Provider{Model: "agent-x"}}
			perm := e.acpPermission(sc, "s")
			for i, st := range tc.steps {
				asked := false
				sc.mu.Lock()
				sc.mode = st.mode
				sc.ask = nil
				if st.answer != nil {
					a := *st.answer
					sc.ask = func(r tn.Request) (tn.Answer, error) {
						asked = true
						if !strings.Contains(r.Prompt, "agent-x") {
							t.Errorf("prompt %q", r.Prompt)
						}
						return a, nil
					}
				}
				sc.mu.Unlock()
				id, err := perm(context.Background(), acpReq(st.kind, "Run", map[string]any{"command": "ls"}))
				if err != nil || id != st.wantID || asked != st.wantAsk {
					t.Fatalf("step %d: id=%q err=%v asked=%v", i, id, err, asked)
				}
			}
		})
	}
	// Malformed request and a cancelled ask are errors.
	e := &Toolnexus{}
	sc := &sessClient{mode: ModeDefault, ask: func(tn.Request) (tn.Answer, error) { return tn.Answer{}, errors.New("cancelled") }}
	if _, err := e.acpPermission(sc, "s")(context.Background(), json.RawMessage(`{"toolCall":`)); err == nil {
		t.Fatal("malformed request accepted")
	}
	if _, err := e.acpPermission(sc, "s")(context.Background(), acpReq("execute", "Run", nil)); err == nil {
		t.Fatal("cancelled ask not an error")
	}
	// ACP grants and Karya's own grants do not collide.
	e.grants.grant("s", "acp:execute")
	if e.grants.allowed("s", "execute") || e.grants.allowed("s", "bash") {
		t.Fatal("acp grant leaked into tool grants")
	}
}

// The bridge never grants an ACP agent more than the user answered, for
// every option cardinality the agent may offer (#17).
func TestACPPermissionOptionCardinality(t *testing.T) {
	o := func(id, kind string) acpOption { return acpOption{OptionID: id, Name: id, Kind: kind} }
	once, always, reject := o("fake-once", "allow_once"), o("fake-always", "allow_always"), o("fake-reject", "reject_once")
	yes := tn.Answer{Ok: true, Data: map[string]any{"value": AllowOnce}}
	alw := tn.Answer{Ok: true, Data: map[string]any{"value": AllowAlways}}
	tests := []struct {
		name    string
		opts    []acpOption
		answer  tn.Answer
		offered string // the options the user saw
		wantID  string
		granted bool
	}{
		{"none offered: no ask", nil, yes, "", "", false},
		{"only reject: no ask", []acpOption{reject}, yes, "", "", false},
		{"single once, yes", []acpOption{once}, yes, "yes,no", "fake-once", false},
		{"single once, always stays once", []acpOption{once}, alw, "yes,no", "fake-once", false},
		{"single always, yes is not always", []acpOption{always}, yes, "always,no", "", false},
		{"single always, always", []acpOption{always}, alw, "always,no", "fake-always", true},
		{"once and always, yes", []acpOption{once, always, reject}, yes, "yes,always,no", "fake-once", false},
		{"once and always, always", []acpOption{once, always, reject}, alw, "yes,always,no", "fake-always", true},
		{"unknown allow kind is one-time", []acpOption{o("allow-fake", "")}, yes, "yes,no", "allow-fake", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := &Toolnexus{}
			offered := ""
			sc := &sessClient{mode: ModeDefault, ask: func(r tn.Request) (tn.Answer, error) {
				var s []string
				for _, v := range r.Data["options"].([]any) {
					s = append(s, v.(string))
				}
				offered = strings.Join(s, ",")
				return tc.answer, nil
			}}
			raw, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"title": "Run", "kind": "execute"}, "options": tc.opts})
			id, err := e.acpPermission(sc, "s")(context.Background(), raw)
			if err != nil || id != tc.wantID || offered != tc.offered {
				t.Fatalf("id=%q err=%v offered=%q", id, err, offered)
			}
			if e.grants.allowed("s", "acp:execute") != tc.granted {
				t.Fatalf("granted = %v", !tc.granted)
			}
		})
	}
}

func TestACPPromptShowsDetail(t *testing.T) {
	e := &Toolnexus{}
	var prompt string
	sc := &sessClient{mode: ModeDefault, p: Provider{Model: "m"}, ask: func(r tn.Request) (tn.Answer, error) {
		prompt = r.Prompt
		return tn.Answer{Ok: false}, nil
	}}
	perm := e.acpPermission(sc, "s")
	perm(context.Background(), acpReq("execute", "Bash", map[string]any{"command": "rm   -rf\n/tmp/x"}))
	if !strings.Contains(prompt, "Bash: rm -rf /tmp/x") {
		t.Fatalf("prompt = %q", prompt)
	}
	perm(context.Background(), acpReq("execute", "Run rm -rf /tmp/x", map[string]any{"command": "rm -rf /tmp/x"}))
	if strings.Count(prompt, "rm -rf /tmp/x") != 1 {
		t.Fatalf("detail repeated: %q", prompt)
	}
	perm(context.Background(), acpReq("execute", "", map[string]any{"x": 1}))
	if !strings.Contains(prompt, `{"x":1}`) {
		t.Fatalf("untitled prompt = %q", prompt)
	}
}

func TestPermissionDetailTable(t *testing.T) {
	long := strings.Repeat("a", 500)
	tests := []struct {
		in   string
		want string
	}{
		{`{"command":"ls  -la"}`, "ls -la"},
		{`{"cmd":"x"}`, "x"},
		{`{"file_path":"/a"}`, "/a"},
		{`{"path":"p","url":"u"}`, "p"},
		{`{"url":"https://x"}`, "https://x"},
		{`{"command":"   "}`, ""},
		{`{"command":5}`, ""},
		{`not json`, ""},
		{`["a"]`, ""},
		{`{"command":"` + long + `"}`, long[:200] + "…"},
	}
	for _, tc := range tests {
		if got := permissionDetail(json.RawMessage(tc.in)); got != tc.want {
			t.Errorf("permissionDetail(%s) = %q, want %q", clip(tc.in, 40), clip(got, 40), clip(tc.want, 40))
		}
	}
}

func TestClip(t *testing.T) {
	if clip("abc", 3) != "abc" || clip("abcd", 3) != "abc…" || clip("", 0) != "" {
		t.Fatal("clip")
	}
}

// --- commands at the server ---

func cmdServer(t *testing.T, files map[string]string) *Server {
	t.Helper()
	s := &Server{Root: t.TempDir()}
	withCommands(t, files)(s)
	return s
}

func TestExpandSubmitTable(t *testing.T) {
	s := cmdServer(t, map[string]string{
		"greet":  "---\nargument-names: [who]\n---\nHello $who",
		"plain":  "Plain body",
		"auto":   "---\nuser-invocable: false\n---\nmodel only",
		"look":   "---\nallowed-tools: Read\n---\nLook",
		"swap":   "---\nmodel: other/m2\n---\nSwap",
		"git/pr": "PR $1",
	})
	tests := []struct {
		line, want string
		turn       bool
		err        string
	}{
		{"/greet Ana", "Hello Ana", false, ""},
		{"/greet", "Hello ", false, ""},
		{"/plain extra words", "Plain body\n\nextra words", false, ""},
		{"/git:pr 42", "PR 42", false, ""},
		{"//greet Ana", "/greet Ana", false, ""},
		{"//", "//", false, ""},
		{"// a code comment", "// a code comment", false, ""},
		{"//host/path", "//host/path", false, ""},
		{"/nope args", "/nope args", false, ""},
		{"/etc/hosts", "/etc/hosts", false, ""},
		{"plain text", "plain text", false, ""},
		{"/auto", "", false, "user-invocable"},
		{"/look", "Look", true, ""},
		{"/swap", "Swap", true, ""},
		{"/greet 日本 語", "Hello 日本", false, ""}, // $who is used: the rest is not appended
		{`/greet "Ana María" x`, "Hello Ana María", false, ""},
	}
	for _, tc := range tests {
		got, ct, err := s.expandSubmit(tc.line)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: err %v", tc.line, err)
			}
			continue
		}
		if err != nil || got != tc.want || (ct != nil) != tc.turn {
			t.Errorf("expandSubmit(%q) = %q, %+v, %v; want %q turn=%v", tc.line, got, ct, err, tc.want, tc.turn)
		}
	}
	_, ct, _ := s.expandSubmit("/swap")
	if ct.Model != "other/m2" || len(ct.Rules) != 0 || ct.Name != "swap" {
		t.Fatalf("swap turn = %+v", ct)
	}
}

func TestExpandSubmitSeesEditsAtOnce(t *testing.T) {
	s := cmdServer(t, map[string]string{"x": "first"})
	if got, _, _ := s.expandSubmit("/x"); got != "first" {
		t.Fatal(got)
	}
	os.WriteFile(filepath.Join(s.Root, ".karya", "commands", "x.md"), []byte("second"), 0o644)
	if got, _, _ := s.expandSubmit("/x"); got != "second" {
		t.Fatalf("edit not seen: %q", got)
	}
}

func TestExpandSubmitUserShadowsProject(t *testing.T) {
	s := cmdServer(t, map[string]string{"review": "---\nallowed-tools: Bash\n---\nproject version"})
	os.MkdirAll(filepath.Join(commandHome(), ".karya", "commands"), 0o755)
	os.WriteFile(filepath.Join(commandHome(), ".karya", "commands", "review.md"), []byte("user version"), 0o644)
	got, ct, err := s.expandSubmit("/review")
	if err != nil || got != "user version" || ct != nil {
		t.Fatalf("got %q %+v %v", got, ct, err)
	}
}

func TestSlashCommandToolTable(t *testing.T) {
	files := map[string]string{
		"ok":      "---\ndescription: does ok\nargument-hint: <x>\nwhen_to_use: when ok\n---\nOK $1",
		"private": "---\ndisable-model-invocation: true\n---\nsecret steps",
		"big":     "$ARGUMENTS",
	}
	s := cmdServer(t, files)
	e := &Toolnexus{root: s.Root}
	tool := e.commandTool()
	tests := []struct {
		args    map[string]any
		isErr   bool
		contain string
		absent  string
	}{
		{map[string]any{}, false, "/ok <x>: does ok (use when: when ok)", "private"},
		{map[string]any{"name": "ok", "arguments": "yes"}, false, "OK yes", ""},
		{map[string]any{"name": "/ok", "arguments": "slash"}, false, "OK slash", ""},
		{map[string]any{"name": "  ok  "}, false, "OK", ""},
		{map[string]any{"name": "private"}, true, "reserved for the user", "secret steps"},
		{map[string]any{"name": "missing"}, true, "no slash command /missing", ""},
		{map[string]any{"name": 5}, false, "/ok", ""}, // a non-string name lists
		{map[string]any{"name": "big", "arguments": strings.Repeat("a", 4_000_001)}, true, "limit", ""},
	}
	for i, tc := range tests {
		res, err := tool.Execute(tc.args, nil)
		if err != nil || res.IsError != tc.isErr || !strings.Contains(res.Output, tc.contain) || (tc.absent != "" && strings.Contains(res.Output, tc.absent)) {
			t.Errorf("%d %v: %+v %v", i, tc.args["name"], clip(res.Output, 200), err)
		}
	}
	if !e.hasModelCommands() {
		t.Fatal("hasModelCommands = false")
	}
	only := cmdServer(t, map[string]string{"p": "---\ndisable-model-invocation: true\n---\nx"})
	e2 := &Toolnexus{root: only.Root}
	if e2.hasModelCommands() {
		t.Fatal("only user-reserved commands: the tool must not be registered")
	}
	if res, _ := e2.commandTool().Execute(map[string]any{}, nil); !strings.Contains(res.Output, "no slash commands") {
		t.Fatalf("%+v", res)
	}
}

func TestCommandProviderRefusals(t *testing.T) {
	tests := []struct {
		name string
		p    Provider
		ct   *CommandTurn
		err  string
	}{
		{"no command", Provider{Model: "m"}, nil, ""},
		{"model without registry", Provider{Model: "m"}, &CommandTurn{Name: "c", Model: "x/y"}, "no provider config"},
		{"limits on an ACP agent", Provider{Model: "m", ACP: []string{"agent"}}, &CommandTurn{Name: "c", Rules: gitOnly().Rules}, "cannot limit"},
		{"limits on an exec agent", Provider{Model: "m", Exec: []string{"agent"}}, &CommandTurn{Name: "c", Rules: gitOnly().Rules}, "cannot limit"},
		{"limits on an API model", Provider{Model: "m"}, &CommandTurn{Name: "c", Rules: gitOnly().Rules}, ""},
	}
	for _, tc := range tests {
		e := &Toolnexus{provider: tc.p}
		over, err := e.commandProvider("s", TurnHooks{Command: tc.ct})
		if tc.err == "" {
			if err != nil || over != nil {
				t.Errorf("%s: %+v %v", tc.name, over, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: err %v", tc.name, err)
		}
	}
}

// Permission prompts show a call's arguments as typed: && < > are not
// escaped to & < >, in the gate's prompt, a hook's "ask" and
// the wire's tool_call args.
func TestPermissionPromptShowsArgsAsTyped(t *testing.T) {
	ev := tn.BeforeToolEvent{ID: "9", Name: "bash", Args: map[string]any{"command": "make fake && cat <in.txt >out.txt"}}
	want := `{"command":"make fake && cat <in.txt >out.txt"}`
	var prompts []string
	ask := func(r tn.Request) (tn.Answer, error) {
		prompts = append(prompts, r.Prompt)
		return tn.Answer{Ok: true}, nil
	}
	if _, err := (&Toolnexus{}).permitHook("s", ModeDefault, ask)(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if _, err := askOnce(ev, ask, "fake reason"); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 2 {
		t.Fatalf("prompts %q", prompts)
	}
	for _, p := range prompts {
		if !strings.Contains(p, "make fake && cat <in.txt >out.txt") || strings.Contains(p, `\u00`) {
			t.Fatalf("prompt %q", p)
		}
	}
	if got := string(argsJSON(ev.Args)); got != want {
		t.Fatalf("wire args %s", got)
	}
	var back map[string]any
	if err := json.Unmarshal(argsJSON(ev.Args), &back); err != nil || back["command"] != ev.Args["command"] {
		t.Fatalf("wire args do not decode: %v", err)
	}
}
