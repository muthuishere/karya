package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
)

func TestIssue56SubagentDefaultsAndLockAgentModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KARYA_SUBAGENT_MODEL", "cheap-default")
	t.Setenv("KARYA_SUBAGENT_EFFORT", "low")
	t.Setenv("KARYA_LOCK_AGENT_MODEL", "")

	e := &Toolnexus{
		root:     t.TempDir(),
		provider: Provider{Style: tn.StyleOpenAI, Model: "opus-coord"},
	}
	ti := &turnInfo{session: "s1", p: e.provider}

	// (a) Default subagent model + effort apply when agent file sets none.
	p1, err := e.resolveSubagentProvider("s1", "", ti, subagentType{Name: "explore"})
	if err != nil || p1.Model != "cheap-default" || p1.Thinking != "low" {
		t.Fatalf("(a) default subagent provider = %+v err=%v", p1, err)
	}

	// Agent file effort overrides default SubagentEffort.
	p2, err := e.resolveSubagentProvider("s1", "", ti, subagentType{Name: "scout", Model: "scout-cheap", Effort: "medium"})
	if err != nil || p2.Model != "scout-cheap" || p2.Thinking != "medium" {
		t.Fatalf("(a) agent file model+effort = %+v err=%v", p2, err)
	}

	// Without LockAgentModel, call-site model override wins.
	p3, _ := e.resolveSubagentProvider("s1", "opus-override", ti, subagentType{Name: "scout", Model: "scout-cheap"})
	if p3.Model != "opus-override" {
		t.Fatalf("unlocked call override = %q, want opus-override", p3.Model)
	}

	// (b) With LockAgentModel=true, agent file's model beats call-site override.
	t.Setenv("KARYA_LOCK_AGENT_MODEL", "true")
	p4, _ := e.resolveSubagentProvider("s1", "opus-override", ti, subagentType{Name: "scout", Model: "scout-cheap"})
	if p4.Model != "scout-cheap" {
		t.Fatalf("(b) locked agent model leaked override: got %q, want scout-cheap", p4.Model)
	}
}

func TestIssue56SubagentIdentityHooksAndUsageLedger(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)

	// Record SubagentStart, PreToolUse, and SubagentStop hook payloads to a file.
	logFile := filepath.Join(t.TempDir(), "hooks.jsonl")
	karyaDir := filepath.Join(home, ".karya")
	_ = os.MkdirAll(karyaDir, 0o700)
	hookCmd := `cat >> ` + logFile + `; echo "" >> ` + logFile
	settings := map[string]any{
		"hooks": map[string]any{
			"SubagentStart": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCmd}}}},
			"SubagentStop":  []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCmd}}}},
			"PreToolUse":    []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCmd}}}},
		},
	}
	b, _ := json.Marshal(settings)
	_ = os.WriteFile(filepath.Join(karyaDir, "karya.json"), b, 0o600)

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "cheap-m", "scout-found-it", 80, 20)
	}))
	defer llm.Close()

	e := &Toolnexus{
		root:     root,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "cheap-m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.loadHooks()

	ti := &turnInfo{session: "s-hooks", p: e.provider}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	spawn := e.threadSpawnTool([]string{"general", "explore"})

	res, err := spawn.Execute(map[string]any{
		"name": "scout-1", "agent": "explore", "background": false, "prompt": "find foo",
	}, &tn.ToolContext{Ctx: ctx, CallID: "c-scout"})
	if err != nil || res.IsError {
		t.Fatalf("spawn: err=%v res=%+v", err, res)
	}

	// Verify (c) SubagentStart and SubagentStop fired with agent_type and usage.
	raw, _ := os.ReadFile(logFile)
	text := string(raw)
	for _, want := range []string{`"hook_event_name":"SubagentStart"`, `"hook_event_name":"SubagentStop"`, `"agent_type":"explore"`, `"input_tokens":80`, `"output_tokens":20`} {
		if !strings.Contains(text, want) {
			t.Fatalf("(c) hook log missing %q:\n%s", want, text)
		}
	}

	// Verify (c) PreToolUse receives agent_id + agent_type from context.
	preGate := e.preToolUse("s-hooks", e.provider, TurnHooks{}, nil)
	_, _ = preGate(withAgentIdentity(context.Background(), "thr-99", "explore"), tn.BeforeToolEvent{
		ID: "tc-1", Name: "read", Args: map[string]any{"path": "a.go"},
	})
	raw2, _ := os.ReadFile(logFile)
	if !strings.Contains(string(raw2), `"agent_id":"thr-99"`) {
		t.Fatalf("(c) PreToolUse missing agent_id:\n%s", string(raw2))
	}

	// Verify (g) per-agent token usage ledger + agent_usage query.
	usage := e.agentUsageList("s-hooks")
	if len(usage) != 1 || usage[0].Agent != "explore" || usage[0].InputTokens != 80 || usage[0].OutputTokens != 20 {
		t.Fatalf("(g) agentUsageList = %+v", usage)
	}
	srv := New("tok", MemorySessions(tn.NewInMemoryConversationStore()))
	srv.SetEngine(e, nil)
	qOut, qErr := queryAgentUsage(srv, context.Background(), "s-hooks", "")
	if qErr != nil || !strings.Contains(qOut, "explore") || !strings.Contains(qOut, "80in/20out") {
		t.Fatalf("(g) queryAgentUsage = %q err=%v", qOut, qErr)
	}
}

func TestIssue56PreToolUseDelegateToAndAutoRouteSearch(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)

	var sawModels []string
	var mu sync.Mutex
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		sawModels = append(sawModels, req.Model)
		mu.Unlock()
		writeSSEText(w, req.Model, "delegated-answer", 30, 10)
	}))
	defer llm.Close()

	// (d) PreToolUse hook returns hookSpecificOutput.delegateTo -> Karya runs worker directly.
	karyaDir := filepath.Join(home, ".karya")
	_ = os.MkdirAll(karyaDir, 0o700)
	delegateCmd := `echo '{"hookSpecificOutput":{"delegateTo":{"agent":"explore","model":"cheap-scout","prompt":"summarize big file"}}}'`
	settings := map[string]any{
		"hooks": map[string]any{
			"PreToolUse": []any{map[string]any{
				"matcher": "read",
				"hooks":   []any{map[string]any{"type": "command", "command": delegateCmd}},
			}},
		},
	}
	b, _ := json.Marshal(settings)
	_ = os.WriteFile(filepath.Join(karyaDir, "karya.json"), b, 0o600)

	e := &Toolnexus{
		root:     root,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "coord-m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.loadHooks()

	gate := e.preToolUse("s-del", e.provider, TurnHooks{}, nil)
	ov, err := gate(context.Background(), tn.BeforeToolEvent{ID: "tc-big", Name: "read", Args: map[string]any{"path": "huge.go"}})
	if err != nil || ov == nil || ov.Result == nil || ov.Result.IsError {
		t.Fatalf("(d) delegateTo override = %+v err=%v", ov, err)
	}
	if !strings.Contains(ov.Result.Output, "delegated-answer") {
		t.Fatalf("(d) expected delegated worker output, got: %s", ov.Result.Output)
	}

	// (e) Built-in auto-routing of long search chains (>= 2 consecutive read/grep calls).
	e2 := &Toolnexus{
		root:     root,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "coord-m", KeyValue: "k"},
		maxTurns: 4,
	}
	e2.routing.overrideCfg = &routingConfig{AutoRouteSearch: 2, SubagentModel: "cheap-search"}
	e2.hk = hooks.New(t.TempDir(), root) // no hooks
	g2 := e2.preToolUse("s-auto", e2.provider, TurnHooks{}, nil)
	ov1, _ := g2(context.Background(), tn.BeforeToolEvent{ID: "r1", Name: "grep", Args: map[string]any{"pattern": "foo"}})
	if ov1 != nil {
		t.Fatalf("(e) 1st search call should not auto-route yet: %+v", ov1)
	}
	ov2, err := g2(context.Background(), tn.BeforeToolEvent{ID: "r2", Name: "read", Args: map[string]any{"path": "a.go"}})
	if err != nil || ov2 == nil || ov2.Result == nil || !strings.Contains(ov2.Result.Output, "delegated-answer") {
		t.Fatalf("(e) 2nd consecutive search call should auto-route to cheap worker: ov=%+v err=%v", ov2, err)
	}

	mu.Lock()
	gotModels := append([]string(nil), sawModels...)
	mu.Unlock()
	if len(gotModels) < 2 || gotModels[0] != "cheap-scout" || gotModels[1] != "cheap-search" {
		t.Fatalf("expected delegated models [cheap-scout cheap-search], got %v", gotModels)
	}
}

func TestIssue56OutputDelegationConstraints(t *testing.T) {
	// (f) Single-file write stays on current model.
	if ok, _ := shouldDelegateOutput([]string{"a.go"}, "anthropic/claude-sonnet-5-5"); ok {
		t.Fatal("single-file write must not delegate")
	}
	// (f) Haiku-class writer is strictly refused (#27 constraint).
	if ok, why := shouldDelegateOutput([]string{"a.go", "b.go"}, "anthropic/claude-3-5-haiku"); ok || !strings.Contains(strings.ToLower(why), "haiku") {
		t.Fatalf("haiku-class writer must be refused, got ok=%v why=%q", ok, why)
	}
	// (f) Multi-file write with non-Haiku writer is allowed.
	if ok, _ := shouldDelegateOutput([]string{"a.go", "b.go"}, "anthropic/claude-sonnet-5-5"); !ok {
		t.Fatal("multi-file write with non-haiku writer should delegate")
	}
}
