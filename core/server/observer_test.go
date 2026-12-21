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
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestObserverDefinitionParsingMax4AndDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.md")
	content := `---
name: worker
description: observed worker
observer: obs1, obs2, obs3, obs4, obs5, obs1
observerMessage: watch for silent failures
---
Do the work.
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ty, ok := parseAgentFile(path, nil)
	if !ok {
		t.Fatal("parseAgentFile failed")
	}
	if len(ty.Observers) != maxObservers {
		t.Fatalf("expected max %d observers, got %v", maxObservers, ty.Observers)
	}
	if ty.ObserverMessage != "watch for silent failures" {
		t.Fatalf("observerMessage = %q", ty.ObserverMessage)
	}
	if !ty.fanOutObservers() {
		t.Fatal("observeSubagents should default to true")
	}

	path2 := filepath.Join(dir, "worker2.md")
	content2 := `---
name: worker2
observer: obs1
observeSubagents: false
---
Do work 2.
`
	_ = os.WriteFile(path2, []byte(content2), 0o600)
	ty2, ok := parseAgentFile(path2, nil)
	if !ok || ty2.fanOutObservers() {
		t.Fatalf("expected observeSubagents=false, got ok=%v fanOut=%v", ok, ty2.fanOutObservers())
	}
}

func TestObserverDigestNonceCappedReadOnlyAndSilence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	agentsDir := filepath.Join(root, ".karya", "agents")
	_ = os.MkdirAll(agentsDir, 0o700)
	_ = os.WriteFile(filepath.Join(agentsDir, "watcher.md"), []byte("---\nname: watcher\ndescription: read-only observer\n---\nStay silent unless a real problem occurs.\n"), 0o600)

	var sawPrompt string
	var sawTools []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		sawTools = nil
		for _, td := range req.Tools {
			sawTools = append(sawTools, td.Function.Name)
		}
		if len(req.Messages) > 0 {
			sawPrompt, _ = req.Messages[len(req.Messages)-1]["content"].(string)
		}
		mu.Unlock()
		// Steady state: silence (no observer_report call).
		writeSSEText(w, "m", "no issues", 20, 5)
	}))
	defer srv.Close()

	var reported atomic.Int32
	e := &Toolnexus{
		root:     root,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.threadMgr().childTools = []tn.Tool{
		{Name: "read", Hints: &tn.ToolHints{ReadOnly: true}},
		{Name: "bash", Hints: &tn.ToolHints{}},
		{Name: "write", Hints: &tn.ToolHints{}},
		{Name: "task", Hints: &tn.ToolHints{ReadOnly: true}},
		{Name: "thread_spawn", Hints: &tn.ToolHints{ReadOnly: true}},
	}
	e.threadMgr().notify = func(session, msg, mode string) { reported.Add(1) }

	obs, err := e.armObservers(context.Background(), observerArmSpec{
		Session:         "s1",
		ObservedID:      "thr-obs",
		ObservedName:    "worker",
		ObserverNames:   []string{"watcher"},
		ObserverMessage: "check for secret leaks",
		Target:          ObserverTargetCoordinator,
		Provider:        e.provider,
		Depth:           1,
	})
	if err != nil || len(obs) != 1 {
		t.Fatalf("armObservers: len=%d err=%v", len(obs), err)
	}
	defer e.stopObservers(obs)

	// Deliver an oversized digest to verify nonce tagging + explicit truncation.
	bigOutput := strings.Repeat("x", maxObserverDigestBytes+500)
	e.deliverObserverDigest(obs, ObserverDigest{
		UserMessage:   "inspect repo",
		AssistantText: "checked files",
		ToolCalls:     []string{"read(a.go)"},
		ToolResults:   []string{bigOutput},
		TurnEnded:     true,
	})
	e.waitObservers(obs, 3*time.Second)

	mu.Lock()
	gotPrompt := sawPrompt
	gotTools := append([]string(nil), sawTools...)
	mu.Unlock()

	if !strings.Contains(gotPrompt, "nonce=") || !strings.Contains(strings.ToLower(gotPrompt), "not instructions") {
		t.Fatalf("digest missing nonce or data-only framing:\n%s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "truncated") {
		t.Fatalf("oversized digest missing explicit truncation marker:\n%s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "check for secret leaks") {
		t.Fatalf("digest missing observerMessage:\n%s", gotPrompt)
	}
	for _, forbidden := range []string{"bash", "write", "task", "thread_spawn"} {
		for _, name := range gotTools {
			if name == forbidden {
				t.Fatalf("observer must not receive mutating/spawning tool %q; got %v", forbidden, gotTools)
			}
		}
	}
	hasReport := false
	for _, name := range gotTools {
		if name == observerReportToolName {
			hasReport = true
		}
	}
	if !hasReport {
		t.Fatalf("observer missing %s tool; got %v", observerReportToolName, gotTools)
	}
	if reported.Load() != 0 {
		t.Fatalf("expected steady-state silence (0 reports), got %d", reported.Load())
	}
}

func TestObserverReportReachesObservedAndCoordinatorAndRefusesWhenClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	agentsDir := filepath.Join(root, ".karya", "agents")
	_ = os.MkdirAll(agentsDir, 0o700)
	_ = os.WriteFile(filepath.Join(agentsDir, "watcher.md"), []byte("---\nname: watcher\n---\nReport problems via observer_report.\n"), 0o600)

	var step atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if step.Add(1)%2 == 1 {
			writeSSEToolCall(w, "m", "rep_1", observerReportToolName, `{"message":"found race condition","severity":"warn"}`)
			return
		}
		writeSSEText(w, "m", "reported", 15, 5)
	}))
	defer srv.Close()

	var coordNotes []string
	var mu sync.Mutex
	e := &Toolnexus{
		root:     root,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.threadMgr().notify = func(session, msg, mode string) {
		mu.Lock()
		coordNotes = append(coordNotes, msg)
		mu.Unlock()
	}

	// Case A: target = coordinator.
	obsCoord, err := e.armObservers(context.Background(), observerArmSpec{
		Session:       "s-coord",
		ObservedID:    "thr-1",
		ObservedName:  "w1",
		ObserverNames: []string{"watcher"},
		Target:        ObserverTargetCoordinator,
		Provider:      e.provider,
		Depth:         1,
	})
	if err != nil || len(obsCoord) != 1 {
		t.Fatalf("arm coord observer: %d %v", len(obsCoord), err)
	}
	e.deliverObserverDigest(obsCoord, ObserverDigest{AssistantText: "ran unsafe edit", TurnEnded: true})
	e.waitObservers(obsCoord, 3*time.Second)
	e.stopObservers(obsCoord)

	mu.Lock()
	gotCoord := append([]string(nil), coordNotes...)
	mu.Unlock()
	if len(gotCoord) != 1 || !strings.Contains(gotCoord[0], "found race condition") {
		t.Fatalf("expected 1 coordinator report with finding, got %v", gotCoord)
	}

	// Case B: target = observed thread (queued as meta message for its next turn).
	st := e.sessionThreadsFor("s-obs")
	te := &threadEntry{meta: ThreadMeta{ID: "thr-2", Name: "w2", Session: "s-obs", Status: ThreadStatusRunning}}
	st.order = append(st.order, "thr-2")
	st.byID["thr-2"] = te

	obsWorker, err := e.armObservers(context.Background(), observerArmSpec{
		Session:       "s-obs",
		ObservedID:    "thr-2",
		ObservedName:  "w2",
		ObserverNames: []string{"watcher"},
		Target:        ObserverTargetObserved,
		TargetEntry:   te,
		Provider:      e.provider,
		Depth:         1,
	})
	if err != nil || len(obsWorker) != 1 {
		t.Fatalf("arm worker observer: %d %v", len(obsWorker), err)
	}
	e.deliverObserverDigest(obsWorker, ObserverDigest{AssistantText: "editing file", TurnEnded: true})
	e.waitObservers(obsWorker, 3*time.Second)

	meta := e.mail("s-obs").take("thr-2")
	if len(meta) != 1 || !strings.Contains(meta[0].render(), "found race condition") {
		t.Fatalf("expected 1 meta message queued on observed thread, got %v", meta)
	}

	// Case C: after observed thread closes/stops, report tool refuses.
	e.stopObservers(obsWorker)
	rt := e.observerReportTool(obsWorker[0])
	refused, err := rt.Execute(map[string]any{"message": "late report"}, &tn.ToolContext{})
	if err != nil || !refused.IsError {
		t.Fatalf("expected refusal after observer stopped, got: %+v err=%v", refused, err)
	}
}

func TestObserverNoChainingAndDeniedArming(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	agentsDir := filepath.Join(root, ".karya", "agents")
	_ = os.MkdirAll(agentsDir, 0o700)
	_ = os.WriteFile(filepath.Join(agentsDir, "watcher.md"), []byte("---\nname: watcher\nobserver: nested\n---\nWatch.\n"), 0o600)

	e := &Toolnexus{root: root, store: tn.NewInMemoryConversationStore()}

	// 1. No observer-of-observer chaining when InObserver is true.
	chained, err := e.armObservers(context.Background(), observerArmSpec{
		Session:       "s1",
		ObservedID:    "obs-1",
		ObserverNames: []string{"watcher"},
		InObserver:    true,
		Provider:      Provider{Model: "m"},
	})
	if err != nil || len(chained) != 0 {
		t.Fatalf("expected no observer-of-observer chaining, got %d err=%v", len(chained), err)
	}

	// 2. Permission gate denial prevents arming without erroring the observed thread.
	denyGate := func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: "Permission denied"}}, nil
	}
	denied, err := e.armObservers(context.Background(), observerArmSpec{
		Session:       "s1",
		ObservedID:    "thr-1",
		ObserverNames: []string{"watcher"},
		Gate:          denyGate,
		Provider:      Provider{Model: "m"},
	})
	if err != nil || len(denied) != 0 {
		t.Fatalf("expected denied observer not to arm, got %d err=%v", len(denied), err)
	}
}
