package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
	tn "github.com/muthuishere/toolnexus/golang"
)

func TestPlanConfigLoadJSONAndYAML(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	// karya.json sets planModel and planThinking.
	if err := os.MkdirAll(filepath.Join(home, ".karya"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providers.GlobalPath(home), []byte(`{
		"model": "ollama/fast",
		"planModel": "ollama/opus",
		"planThinking": "high"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if r.PlanModel != "ollama/opus" || r.PlanThinking != "high" {
		t.Fatalf("json load: planModel=%q planThinking=%q", r.PlanModel, r.PlanThinking)
	}

	// providers.yaml overrides both.
	if err := os.MkdirAll(filepath.Dir(providers.YAMLPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providers.YAMLPath(home), []byte("planModel: ollama/reasoner\nplanThinking: adaptive\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if r.PlanModel != "ollama/reasoner" || r.PlanThinking != "adaptive" {
		t.Fatalf("yaml load: planModel=%q planThinking=%q", r.PlanModel, r.PlanThinking)
	}
}

func newPlanTestEngine(t *testing.T, planModel, planThinking string) *Toolnexus {
	t.Helper()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewToolnexus(context.Background(), t.TempDir(), Provider{
		BaseURL: "http://127.0.0.1:1/v1",
		Style:   tn.StyleOpenAI,
		Model:   "fast",
		NoKey:   true,
	}, loader.Config{}, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close(); st.Close() })
	reg := &providers.Registry{
		Model:        "local/fast",
		PlanModel:    planModel,
		PlanThinking: planThinking,
		P: map[string]*providers.Provider{
			"local": {
				ID:      "local",
				Kind:    providers.KindHTTP,
				Style:   "openai",
				BaseURL: "http://127.0.0.1:1/v1",
				NoKey:   true,
				Models: map[string]providers.Model{
					"fast":   {},
					"smart":  {},
					"custom": {},
				},
				Default: "fast",
			},
		},
	}
	if err := e.UseRegistry(reg, "local/fast"); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestPlanModeEnterExitAndRestore(t *testing.T) {
	t.Setenv("KARYA_PLAN_MODEL", "")
	e := newPlanTestEngine(t, "local/smart", "high")

	if e.ModelFor("s1") != "local/fast" {
		t.Fatalf("initial model=%q, want local/fast", e.ModelFor("s1"))
	}

	// Enter Plan Mode using configured planModel.
	out, err := e.EnterPlanMode("s1", "")
	if err != nil {
		t.Fatal(err)
	}
	if !e.InPlanMode("s1") {
		t.Fatal("expected s1 to be in Plan Mode")
	}
	if e.ModelFor("s1") != "local/smart" {
		t.Fatalf("plan model=%q, want local/smart", e.ModelFor("s1"))
	}
	if !strings.Contains(out, "plan mode: on (model: local/smart)") {
		t.Fatalf("unexpected enter output: %q", out)
	}

	// Simulate writing a plan file so exit queues a handoff reminder.
	e.recordPlanFile("s1", ".karya/plans/s1.md")

	// Exit Plan Mode restores previous execution model and queues reminder.
	out = e.ExitPlanMode("s1")
	if e.InPlanMode("s1") {
		t.Fatal("expected s1 to have exited Plan Mode")
	}
	if e.ModelFor("s1") != "local/fast" {
		t.Fatalf("restored model=%q, want local/fast", e.ModelFor("s1"))
	}
	if !strings.Contains(out, "plan mode: off (restored local/fast)") {
		t.Fatalf("unexpected exit output: %q", out)
	}
	rems := e.takeReminders("s1")
	if len(rems) == 0 || !strings.Contains(rems[0], ".karya/plans/s1.md") {
		t.Fatalf("expected handoff reminder pointing to plan file, got %v", rems)
	}
}

func TestPlanModeExplicitModelAndInvalidRef(t *testing.T) {
	t.Setenv("KARYA_PLAN_MODEL", "")
	e := newPlanTestEngine(t, "local/smart", "")

	// Invalid ref must error and leave mode and model unchanged.
	if _, err := e.EnterPlanMode("s1", "nosuch/model"); err == nil {
		t.Fatal("expected error for unknown provider/model")
	}
	if e.InPlanMode("s1") {
		t.Fatal("mode changed after invalid ref")
	}
	if e.ModelFor("s1") != "local/fast" {
		t.Fatalf("model changed after invalid ref: %q", e.ModelFor("s1"))
	}

	// Valid explicit ref overrides configured planModel.
	out, err := e.EnterPlanMode("s1", "local/custom")
	if err != nil {
		t.Fatal(err)
	}
	if !e.InPlanMode("s1") || e.ModelFor("s1") != "local/custom" || !strings.Contains(out, "local/custom") {
		t.Fatalf("explicit enter: active=%v model=%q out=%q", e.InPlanMode("s1"), e.ModelFor("s1"), out)
	}

	// Exiting restores local/fast.
	e.ExitPlanMode("s1")
	if e.ModelFor("s1") != "local/fast" {
		t.Fatalf("restored=%q want local/fast", e.ModelFor("s1"))
	}
}

func TestPlanModeEnvFallback(t *testing.T) {
	t.Setenv("KARYA_PLAN_MODEL", "local/smart")
	e := newPlanTestEngine(t, "", "")

	if _, err := e.EnterPlanMode("s1", ""); err != nil {
		t.Fatal(err)
	}
	if e.ModelFor("s1") != "local/smart" {
		t.Fatalf("env fallback model=%q want local/smart", e.ModelFor("s1"))
	}
}

func TestPlanGateEnforcement(t *testing.T) {
	e := newPlanTestEngine(t, "", "")
	// permitHook must still enforce Plan Mode even when waitFor == nil.
	gate := e.permitHook("s1", ModePlan, nil)
	if gate == nil {
		t.Fatal("permitHook returned nil in ModePlan")
	}

	cases := []struct {
		name      string
		ev        tn.BeforeToolEvent
		wantBlock bool
	}{
		{"read allowed", tn.BeforeToolEvent{Name: "read", Args: map[string]any{"path": "main.go"}}, false},
		{"glob allowed", tn.BeforeToolEvent{Name: "glob", Args: map[string]any{"pattern": "*.go"}}, false},
		{"grep allowed", tn.BeforeToolEvent{Name: "grep", Args: map[string]any{"pattern": "foo"}}, false},
		{"ls allowed", tn.BeforeToolEvent{Name: "ls"}, false},
		{"web_search allowed", tn.BeforeToolEvent{Name: "web_search"}, false},
		{"read-only MCP allowed", tn.BeforeToolEvent{Name: "mcp__docs__get", Hints: &tn.ToolHints{ReadOnly: true}}, false},
		{"write own plan file allowed", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": ".karya/plans/s1.md"}}, false},
		{"edit own plan file allowed", tn.BeforeToolEvent{Name: "edit", Args: map[string]any{"path": ".karya/plans/s1.md"}}, false},
		{"write docs/specs/*.md allowed", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": "docs/specs/my-feature.md"}}, false},
		{"write alias file_path allowed", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"file_path": "docs/specs/plan.md"}}, false},
		{"bash blocked", tn.BeforeToolEvent{Name: "bash", Args: map[string]any{"command": "rm -rf /"}}, true},
		{"write source file blocked", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": "main.go"}}, true},
		{"edit source file blocked", tn.BeforeToolEvent{Name: "edit", Args: map[string]any{"path": "core/server/permit.go"}}, true},
		{"write other session plan blocked", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": ".karya/plans/s2.md"}}, true},
		{"write traversal blocked", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": "docs/specs/../../evil.md"}}, true},
		{"write nested docs/specs blocked", tn.BeforeToolEvent{Name: "write", Args: map[string]any{"path": "docs/specs/sub/x.md"}}, true},
		{"mutating MCP blocked", tn.BeforeToolEvent{Name: "mcp__gh__create_issue"}, true},
		{"call_tool wrapping bash blocked", tn.BeforeToolEvent{Name: "call_tool", Args: map[string]any{"name": "bash", "arguments": map[string]any{"command": "echo hi"}}}, true},
	}
	for _, tc := range cases {
		ov, err := gate(context.Background(), tc.ev)
		if err != nil {
			t.Errorf("%s: unexpected err %v", tc.name, err)
			continue
		}
		blocked := ov != nil && ov.Result != nil && ov.Result.IsError
		if blocked != tc.wantBlock {
			t.Errorf("%s: blocked=%v want %v (ov=%+v)", tc.name, blocked, tc.wantBlock, ov)
			continue
		}
		if blocked && !strings.Contains(ov.Result.Output, "blocked in plan mode; exit plan mode to make changes") {
			t.Errorf("%s: unexpected block message %q", tc.name, ov.Result.Output)
		}
	}
}

func TestPlanReminderText(t *testing.T) {
	e := newPlanTestEngine(t, "", "")
	r := e.planReminder("sess-42")
	for _, want := range []string{"Plan Mode", "read-only", ".karya/plans/sess-42.md", "docs/specs/", "write_plan", "exit_plan_mode"} {
		if !strings.Contains(r, want) {
			t.Errorf("planReminder missing %q in %q", want, r)
		}
	}
}

func TestPlanToolsWriteAndExitApproval(t *testing.T) {
	e := newPlanTestEngine(t, "local/smart", "high")
	session := "s-plan-tools"
	wt := e.writePlanTool()
	et := e.exitPlanModeTool()

	// Outside plan mode, both tools refuse.
	ctx := context.WithValue(context.Background(), turnKey{}, &turnInfo{session: session})
	if res, err := wt.Execute(map[string]any{"title": "T", "summary": "S", "markdown": "M"}, &tn.ToolContext{Ctx: ctx}); err != nil || !res.IsError {
		t.Fatalf("write_plan outside plan mode should error: res=%+v err=%v", res, err)
	}
	if res, err := et.Execute(map[string]any{}, &tn.ToolContext{Ctx: ctx}); err != nil || !res.IsError {
		t.Fatalf("exit_plan_mode outside plan mode should error: res=%+v err=%v", res, err)
	}

	// Enter plan mode -> model swaps to local/smart.
	if _, err := e.EnterPlanMode(session, ""); err != nil {
		t.Fatal(err)
	}
	if got := e.ModelFor(session); got != "local/smart" {
		t.Fatalf("expected plan model local/smart, got %s", got)
	}

	// write_plan refuses path outside allowed plan targets.
	if res, err := wt.Execute(map[string]any{"title": "T", "summary": "S", "markdown": "M", "path": "main.go"}, &tn.ToolContext{Ctx: ctx}); err != nil || !res.IsError {
		t.Fatalf("write_plan to main.go should error: res=%+v err=%v", res, err)
	}

	// write_plan writes default .karya/plans/<session>.md.
	res, err := wt.Execute(map[string]any{"title": "Auth Refactor", "summary": "Split token check", "markdown": "## Steps\n1. Split"}, &tn.ToolContext{Ctx: ctx})
	if err != nil || res.IsError {
		t.Fatalf("write_plan failed: res=%+v err=%v", res, err)
	}
	data, err := os.ReadFile(filepath.Join(e.root, ".karya", "plans", session+".md"))
	if err != nil || !strings.Contains(string(data), "# Auth Refactor") {
		t.Fatalf("plan file missing content: %v %q", err, string(data))
	}

	// Reject in exit_plan_mode keeps Plan Mode and plan model active.
	rejectCtx := context.WithValue(context.Background(), turnKey{}, &turnInfo{
		session: session,
		h: TurnHooks{
			WaitFor: func(req tn.Request) (tn.Answer, error) {
				if !strings.Contains(req.Prompt, "Auth Refactor") {
					t.Errorf("approval prompt missing title: %q", req.Prompt)
				}
				return tn.Answer{Ok: false}, nil
			},
		},
	})
	if res, err := et.Execute(map[string]any{}, &tn.ToolContext{Ctx: rejectCtx}); err != nil || res.IsError || !strings.Contains(res.Output, "remaining in plan mode") {
		t.Fatalf("reject exit_plan_mode unexpected: res=%+v err=%v", res, err)
	}
	if !e.InPlanMode(session) || e.ModelFor(session) != "local/smart" {
		t.Fatalf("reject should keep plan mode and opus, got inPlan=%v model=%s", e.InPlanMode(session), e.ModelFor(session))
	}

	// Approve in exit_plan_mode exits Plan Mode, restores execution model, and queues handoff reminder.
	approveCtx := context.WithValue(context.Background(), turnKey{}, &turnInfo{
		session: session,
		h: TurnHooks{
			WaitFor: func(req tn.Request) (tn.Answer, error) {
				return tn.Answer{Ok: true}, nil
			},
		},
	})
	if res, err := et.Execute(map[string]any{}, &tn.ToolContext{Ctx: approveCtx}); err != nil || res.IsError || !strings.Contains(res.Output, "plan approved") {
		t.Fatalf("approve exit_plan_mode unexpected: res=%+v err=%v", res, err)
	}
	if e.InPlanMode(session) {
		t.Fatal("expected plan mode off after approval")
	}
	if got := e.ModelFor(session); got != "local/fast" {
		t.Fatalf("expected execution model local/fast restored, got %s", got)
	}
	if rem := e.reminderText(session); !strings.Contains(rem, ".karya/plans/"+session+".md") {
		t.Fatalf("expected handoff reminder pointing to plan file, got %q", rem)
	}
}

func TestPlanToolsHeadlessExit(t *testing.T) {
	e := newPlanTestEngine(t, "local/smart", "")
	session := "s-plan-headless"
	if _, err := e.EnterPlanMode(session, ""); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), turnKey{}, &turnInfo{session: session})
	wt := e.writePlanTool()
	et := e.exitPlanModeTool()
	if res, err := wt.Execute(map[string]any{"title": "Headless", "summary": "Auto plan", "markdown": "Steps"}, &tn.ToolContext{Ctx: ctx}); err != nil || res.IsError {
		t.Fatalf("write_plan failed: res=%+v err=%v", res, err)
	}
	// Headless has nil WaitFor: should succeed without blocking.
	res, err := et.Execute(map[string]any{}, &tn.ToolContext{Ctx: ctx})
	if err != nil || res.IsError || !strings.Contains(res.Output, "headless") {
		t.Fatalf("headless exit_plan_mode failed: res=%+v err=%v", res, err)
	}
}

// Two quick shift+tabs send "plan on" and "plan off" back to back. They take
// effect in that order, and before a query or prompt sent after them:
// otherwise the terminal says bypass while the server still blocks changes.
func TestPlanQueriesTakeEffectInOrder(t *testing.T) {
	h := start(t, reply{texts: []string{"hi"}}, reply{})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "go", Mode: ModeBypass})
	fs := c.until(wire.KindDone)
	sess := fs[len(fs)-1].Session
	for i := range 300 {
		var seqs []uint64
		for _, arg := range []string{"on", "off", "on", "off", "status"} {
			seqs = append(seqs, c.send(wire.Frame{Kind: wire.KindQuery, Query: "plan", Text: arg, Session: sess}))
		}
		for j, seq := range seqs {
			f := c.recv()
			if f.ReplyTo != seq {
				t.Fatalf("round %d: answer %d is for request %d, want %d", i, j, f.ReplyTo, seq)
			}
			if j == len(seqs)-1 && f.Output != "plan mode: off" {
				t.Fatalf("round %d: after on, off, on, off: %q", i, f.Output)
			}
		}
	}
}
