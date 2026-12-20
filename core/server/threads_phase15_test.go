package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

func writeSSEText(w http.ResponseWriter, model, text string, promptTok, compTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk1, _ := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": model,
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": text},
		}},
	})
	chunk2, _ := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": model,
		"usage":   map[string]any{"prompt_tokens": promptTok, "completion_tokens": compTok, "total_tokens": promptTok + compTok},
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	})
	_, _ = w.Write([]byte("data: " + string(chunk1) + "\n\ndata: " + string(chunk2) + "\n\ndata: [DONE]\n\n"))
}

func writeSSEToolCall(w http.ResponseWriter, model, callID, name, argsJSON string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk1, _ := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": model,
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"index": 0, "id": callID, "type": "function",
					"function": map[string]any{"name": name, "arguments": argsJSON},
				}},
			},
		}},
	})
	chunk2, _ := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": model,
		"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	})
	_, _ = w.Write([]byte("data: " + string(chunk1) + "\n\ndata: " + string(chunk2) + "\n\ndata: [DONE]\n\n"))
}

func TestPhase15ForkInheritsContextAndRefusesNestedFork(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var sawMessages [][]map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		sawMessages = append(sawMessages, req.Messages)
		mu.Unlock()
		// Echo whether the fork saw the coordinator's prior secret fact without re-briefing.
		joined, _ := json.Marshal(req.Messages)
		ans := "missing-context"
		if strings.Contains(string(joined), "ORBIT-77") {
			ans = "saw-ORBIT-77 model=" + req.Model
		}
		writeSSEText(w, req.Model, ans, 50, 12)
	}))
	defer srv.Close()

	store := tn.NewInMemoryConversationStore()
	// Seed coordinator session with a prior turn containing ORBIT-77.
	_ = store.Save("sess-fork", []any{
		map[string]any{"role": "user", "content": "Remember codename ORBIT-77."},
		map[string]any{"role": "assistant", "content": "Noted ORBIT-77."},
	})

	coordProv := Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "coord-model", KeyValue: "k"}
	e := &Toolnexus{root: t.TempDir(), store: store, provider: coordProv, maxTurns: 4}
	e.threadMgr().childTools = nil

	spawn := e.threadSpawnTool([]string{"general", "explore"})
	ti := &turnInfo{session: "sess-fork", p: coordProv, depth: 0}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)

	// 1. Fork inherits coordinator conversation AND ignores model override.
	res, err := spawn.Execute(map[string]any{
		"name":       "audit-fork",
		"style":      ThreadStyleFork,
		"model":      "ignored-override-model",
		"background": false,
		"prompt":     "What is the codename?",
	}, &tn.ToolContext{Ctx: ctx, CallID: "c-fork"})
	if err != nil || res.IsError {
		t.Fatalf("fork spawn failed: err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Output, "saw-ORBIT-77") || !strings.Contains(res.Output, "model=coord-model") {
		t.Fatalf("fork did not inherit context/model: %s", res.Output)
	}

	// 2. Fork inside a fork must be refused loudly.
	nestedTI := &turnInfo{session: "sess-fork", p: coordProv, depth: 1, inFork: true}
	nestedCtx := context.WithValue(context.Background(), turnKey{}, nestedTI)
	res2, err := spawn.Execute(map[string]any{
		"name":   "nested-fork",
		"style":  ThreadStyleFork,
		"prompt": "try nested fork",
	}, &tn.ToolContext{Ctx: nestedCtx, CallID: "c-nested"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !res2.IsError || !strings.Contains(strings.ToLower(res2.Output), "fork") {
		t.Fatalf("expected loud refusal for fork-inside-fork, got: %+v", res2)
	}
}

func TestPhase15CompletionNotificationOnceWithStatusSummaryResultUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "m", "audit complete: 0 issues", 120, 30)
	}))
	defer srv.Close()

	var notes []string
	var nmu sync.Mutex
	gotNote := make(chan struct{}, 4)

	e := &Toolnexus{
		root:     t.TempDir(),
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.threadMgr().notify = func(session, msg, mode string) {
		nmu.Lock()
		notes = append(notes, msg)
		nmu.Unlock()
		gotNote <- struct{}{}
	}

	spawn := e.threadSpawnTool([]string{"general"})
	ti := &turnInfo{session: "sess-bg", p: e.provider}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)

	res, err := spawn.Execute(map[string]any{
		"name":   "bg-worker",
		"prompt": "run audit",
	}, &tn.ToolContext{Ctx: ctx, CallID: "c-bg"})
	if err != nil || res.IsError {
		t.Fatalf("bg spawn: err=%v res=%+v", err, res)
	}

	select {
	case <-gotNote:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for completion notification")
	}
	time.Sleep(100 * time.Millisecond)

	nmu.Lock()
	defer nmu.Unlock()
	if len(notes) != 1 {
		t.Fatalf("expected exactly 1 notification, got %d: %v", len(notes), notes)
	}
	n := notes[0]
	for _, want := range []string{"status=completed", "summary=", "audit complete: 0 issues", "tokens=120in/30out"} {
		if !strings.Contains(n, want) {
			t.Fatalf("notification missing %q:\n%s", want, n)
		}
	}
}

func TestPhase15AutoBackgroundForegroundAfterDelay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		writeSSEText(w, "m", "slow-work-done", 20, 5)
	}))
	defer srv.Close()

	gotNote := make(chan string, 2)
	e := &Toolnexus{
		root:     t.TempDir(),
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	tm := e.threadMgr()
	tm.autoBgDelay = 50 * time.Millisecond
	tm.notify = func(session, msg, mode string) { gotNote <- msg }

	spawn := e.threadSpawnTool([]string{"general"})
	ti := &turnInfo{session: "sess-autobg", p: e.provider}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)

	res, err := spawn.Execute(map[string]any{
		"name":       "slow-fg",
		"background": false,
		"prompt":     "do slow work",
	}, &tn.ToolContext{Ctx: ctx, CallID: "c-fg"})
	if err != nil || res.IsError {
		t.Fatalf("fg auto-bg spawn: err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Output, "background") {
		t.Fatalf("expected auto-background return notice, got: %s", res.Output)
	}

	close(release)
	select {
	case note := <-gotNote:
		if !strings.Contains(note, "status=completed") || !strings.Contains(note, "slow-work-done") {
			t.Fatalf("unexpected auto-bg completion note: %s", note)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto-backgrounded completion notification")
	}
}

func TestPhase15LimitsConcurrencyDepthAndBudgetStop(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		// Keep requesting a tool call so max_tool_calls budget triggers.
		writeSSEToolCall(w, "m", "tc_"+string(rune('0'+n)), "noop", "{}")
	}))
	defer srv.Close()

	e := &Toolnexus{
		root:     t.TempDir(),
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: srv.URL, Model: "m", KeyValue: "k"},
		maxTurns: 10,
	}
	tm := e.threadMgr()
	tm.limits = ThreadLimits{MaxLiveThreads: 1, MaxSpawnDepth: 2}
	tm.childTools = []tn.Tool{{
		Name: "noop", Description: "noop", InputSchema: tn.JSONSchema{"type": "object"},
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) { return tn.ToolResult{Output: "ok"}, nil },
	}}

	spawn := e.threadSpawnTool([]string{"general"})

	// 1. Depth cap refusal.
	deepTI := &turnInfo{session: "sess-lim", p: e.provider, depth: 2}
	resDeep, _ := spawn.Execute(map[string]any{"prompt": "too deep"}, &tn.ToolContext{
		Ctx: context.WithValue(context.Background(), turnKey{}, deepTI), CallID: "c-deep",
	})
	if !resDeep.IsError || !strings.Contains(resDeep.Output, "max_depth") {
		t.Fatalf("expected loud max_depth refusal, got: %+v", resDeep)
	}

	// 2. Concurrency cap refusal when 1 live thread is already running.
	st := e.sessionThreadsFor("sess-lim")
	st.order = append(st.order, "thr-busy")
	st.byID["thr-busy"] = &threadEntry{meta: ThreadMeta{ID: "thr-busy", Status: ThreadStatusRunning}}
	rootTI := &turnInfo{session: "sess-lim", p: e.provider, depth: 0}
	resConc, _ := spawn.Execute(map[string]any{"prompt": "too many"}, &tn.ToolContext{
		Ctx: context.WithValue(context.Background(), turnKey{}, rootTI), CallID: "c-conc",
	})
	if !resConc.IsError || !strings.Contains(resConc.Output, "max_live_threads") {
		t.Fatalf("expected loud max_live_threads refusal, got: %+v", resConc)
	}
	delete(st.byID, "thr-busy")
	st.order = nil

	// 3. Budget stop (max_tool_calls=1) reports incomplete + limit name.
	resBud, _ := spawn.Execute(map[string]any{
		"name":           "budget-worker",
		"background":     false,
		"prompt":         "loop tools",
		"max_tool_calls": float64(1),
	}, &tn.ToolContext{
		Ctx: context.WithValue(context.Background(), turnKey{}, rootTI), CallID: "c-bud",
	})
	if !strings.Contains(resBud.Output, "incomplete") || !strings.Contains(resBud.Output, "max_tool_calls") {
		t.Fatalf("expected incomplete + max_tool_calls budget stop, got: %+v", resBud)
	}
}
