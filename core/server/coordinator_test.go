package server

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
)

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func coordinatorSystemOf(req recordedReq) string {
	for _, m := range req.Messages {
		if m["role"] == "system" {
			s, _ := m["content"].(string)
			return s
		}
	}
	return ""
}

func coordRequestsOf(reqs *[]recordedReq, mu *sync.Mutex) []recordedReq {
	mu.Lock()
	defer mu.Unlock()
	return append([]recordedReq(nil), (*reqs)...)
}

func TestCoordinatorModeDefaultOffAndNarrowsPromptAndTools(t *testing.T) {
	t.Setenv("KARYA_COORDINATOR_MODE", "")
	t.Setenv("KARYA_COORDINATOR_EXTRA_TOOLS", "")
	t.Setenv("KARYA_SUBAGENTS", "on")
	srv, reqsPtr, mu := newRecordingProvider(t, nil)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "coord-model", NoKey: true})

	if e.InCoordinatorMode("plain") {
		t.Fatal("coordinator mode must be off by default")
	}
	runTurn(t, e, "plain", "hello")
	out, err := e.CoordinatorCommand("plain", "on")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "coordinator mode: on") || !strings.Contains(out, "thread_spawn") {
		t.Fatalf("unexpected on status: %q", out)
	}
	if !e.InCoordinatorMode("plain") {
		t.Fatal("coordinator mode did not turn on")
	}
	runTurn(t, e, "plain", "delegate this")

	reqs := coordRequestsOf(reqsPtr, mu)
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	plain, coord := reqs[0], reqs[1]
	if !slices.Contains(plain.Tools, "bash") {
		t.Fatalf("default tools missing bash: %v", plain.Tools)
	}
	if strings.Contains(coordinatorSystemOf(plain), "You are the coordinator") {
		t.Fatal("default prompt already contains coordinator prompt")
	}
	if !strings.Contains(coordinatorSystemOf(coord), "You are the coordinator") {
		t.Fatalf("coordinator prompt not sent: %q", coordinatorSystemOf(coord)[:min(160, len(coordinatorSystemOf(coord)))])
	}
	for _, bad := range []string{"bash", "read", "edit", "write", "grep", "glob", "tool_search", "call_tool"} {
		if slices.Contains(coord.Tools, bad) {
			t.Errorf("coordinator tool surface still exposes %q: %v", bad, coord.Tools)
		}
	}
	want := []string{"task_stop", "thread_archive", "thread_interrupt", "thread_list", "thread_read", "thread_send", "thread_spawn"}
	if got := sortedCopy(coord.Tools); !slices.Equal(got, want) {
		t.Fatalf("coordinator tools = %v, want %v", got, want)
	}

	// Off restores the normal prompt and tool surface.
	out, err = e.CoordinatorCommand("plain", "off")
	if err != nil {
		t.Fatal(err)
	}
	if out != "coordinator mode: off" || e.InCoordinatorMode("plain") {
		t.Fatalf("unexpected off result: %q mode=%v", out, e.InCoordinatorMode("plain"))
	}
	runTurn(t, e, "plain", "normal again")
	reqs = coordRequestsOf(reqsPtr, mu)
	last := reqs[len(reqs)-1]
	if !slices.Contains(last.Tools, "bash") || strings.Contains(coordinatorSystemOf(last), "You are the coordinator") {
		t.Fatalf("leaving coordinator mode did not restore the normal surface: tools=%v", last.Tools)
	}
}

func TestCoordinatorModeCommandRemindersAndEnvGate(t *testing.T) {
	t.Setenv("KARYA_COORDINATOR_MODE", "1")
	t.Setenv("KARYA_COORDINATOR_EXTRA_TOOLS", "web_fetch, message_send")
	t.Setenv("KARYA_SUBAGENTS", "on")
	e, _, _ := newEngine(t, Provider{BaseURL: "http://127.0.0.1:1/v1", Style: tn.StyleOpenAI, Model: "m", NoKey: true})

	if !e.InCoordinatorMode("new") {
		t.Fatal("KARYA_COORDINATOR_MODE=1 should default new sessions to coordinator mode")
	}
	allowed := e.coordinatorAllowedTools()
	if !allowed["web_fetch"] || !allowed["message_send"] || !allowed["thread_spawn"] {
		t.Fatalf("allowed tools missing extras/base: %v", e.coordinatorAllowedList())
	}
	status, err := e.CoordinatorCommand("s1", "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "coordinator mode: on") || !strings.Contains(status, "web_fetch") {
		t.Fatalf("unexpected status: %q", status)
	}
	out, err := e.CoordinatorCommand("s1", "on")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "coordinator mode: on") {
		t.Fatalf("unexpected on output: %q", out)
	}
	// Explicit off beats the env default.
	if _, err := e.CoordinatorCommand("s1", "off"); err != nil {
		t.Fatal(err)
	}
	if e.InCoordinatorMode("s1") {
		t.Fatal("explicit /coordinator off should override KARYA_COORDINATOR_MODE=1")
	}
	reminders := strings.Join(e.takeReminders("s1"), "\n")
	if !strings.Contains(reminders, "Coordinator mode has ended") {
		t.Fatalf("expected exit reminder, got %q", reminders)
	}
	if _, err := e.CoordinatorCommand("s1", "bogus"); err == nil || !strings.Contains(err.Error(), "usage: /coordinator") {
		t.Fatalf("unexpected invalid arg error: %v", err)
	}
	if _, err := e.CoordinatorCommand("", "on"); err == nil {
		t.Fatal("expected error without a session")
	}
}

func TestCoordinatorModeRefusesWithoutWorkerThreads(t *testing.T) {
	t.Setenv("KARYA_COORDINATOR_MODE", "")
	t.Setenv("KARYA_SUBAGENTS", "off")
	e, _, _ := newEngine(t, Provider{BaseURL: "http://127.0.0.1:1/v1", Style: tn.StyleOpenAI, Model: "m", NoKey: true})
	_, err := e.CoordinatorCommand("s1", "on")
	if err == nil || !strings.Contains(err.Error(), "thread_spawn") {
		t.Fatalf("expected refusal naming thread_spawn, got %v", err)
	}
	if e.InCoordinatorMode("s1") {
		t.Fatal("refused enable must leave mode off")
	}
}

func TestCoordinatorHarnessGateAndNarrowedToolkit(t *testing.T) {
	h := &coordinatorHarness{allowed: map[string]bool{"thread_spawn": true}}
	if _, err := h.Hooks().BeforeTool(context.Background(), tn.BeforeToolEvent{Name: "thread_spawn"}); err != nil {
		t.Fatal(err)
	}
	if ov, _ := h.Hooks().BeforeTool(context.Background(), tn.BeforeToolEvent{Name: "thread_spawn"}); ov != nil {
		t.Fatalf("allowed tool refused: %+v", ov)
	}
	for _, ev := range []tn.BeforeToolEvent{
		{Name: "bash"},
		{Name: "call_tool", Args: map[string]any{"name": "bash"}},
	} {
		ov, err := h.Hooks().BeforeTool(context.Background(), ev)
		if err != nil {
			t.Fatal(err)
		}
		if ov == nil || ov.Result == nil || !ov.Result.IsError || !strings.Contains(ov.Result.Output, "Not available in coordinator mode") {
			t.Fatalf("expected refusal for %v, got %+v", ev, ov)
		}
	}
	if ov, _ := h.Hooks().BeforeTool(context.Background(), tn.BeforeToolEvent{Name: "call_tool", Args: map[string]any{"name": "thread_spawn"}}); ov != nil {
		t.Fatalf("allowed call_tool refused: %+v", ov)
	}
}

func TestCoordinatorModeRestoresFromPromptSnapshot(t *testing.T) {
	t.Setenv("KARYA_COORDINATOR_MODE", "")
	t.Setenv("KARYA_COORDINATOR_EXTRA_TOOLS", "")
	t.Setenv("KARYA_SUBAGENTS", "on")
	srv, reqsPtr, mu := newRecordingProvider(t, nil)
	p := Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "coord-model", NoKey: true}
	e, root, _ := newEngine(t, p)
	if _, err := e.CoordinatorCommand("s1", "on"); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "hello")

	// A fresh engine on the same folder, env default off, resumes the saved
	// coordinator snapshot and must restore the mode with it.
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	e2, err := NewToolnexus(context.Background(), root, p, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e2.Close(); st.Close() })
	runTurn(t, e2, "s1", "again")
	if !e2.InCoordinatorMode("s1") {
		t.Fatal("coordinator mode was not restored from the saved prompt snapshot")
	}
	reqs := coordRequestsOf(reqsPtr, mu)
	last := reqs[len(reqs)-1]
	if !strings.Contains(coordinatorSystemOf(last), "You are the coordinator") {
		t.Fatal("restored session did not use the coordinator prompt")
	}
	for _, bad := range []string{"bash", "read", "edit", "write", "grep", "glob"} {
		if slices.Contains(last.Tools, bad) {
			t.Fatalf("restored session exposed %q: %v", bad, last.Tools)
		}
	}
	for _, want := range []string{"thread_spawn", "thread_send", "task_stop"} {
		if !slices.Contains(last.Tools, want) {
			t.Fatalf("restored session missing %q: %v", want, last.Tools)
		}
	}
}
