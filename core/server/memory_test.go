package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/memory"
)

func memEngine(t *testing.T) *Toolnexus {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("KARYA_CROSSMEM", "off")
	e := &Toolnexus{root: t.TempDir(), system: "BASE", clients: map[string]*sessClient{}}
	e.addMemorySection()
	return e
}

func toolCtx(session string, p Provider) *tn.ToolContext {
	return &tn.ToolContext{Ctx: context.WithValue(context.Background(), turnKey{}, &turnInfo{session: session, p: p})}
}

func outcome(t *testing.T, r tn.ToolResult) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Output), &m); err != nil {
		t.Fatalf("not json: %s", r.Output)
	}
	return m
}

func TestMemoryToolsAndSection(t *testing.T) {
	e := memEngine(t)
	if s := e.systemFor(); !strings.Contains(s, "# Memory") || !strings.Contains(s, "## project memory (project)\n(empty)") {
		t.Fatalf("section for an empty store:\n%s", s)
	}
	w, r := e.memoryWriteTool(), e.memoryReadTool()
	tc := toolCtx("s1", Provider{KeyValue: "prov-key-value-123456"})
	res, _ := w.Execute(map[string]any{"file": "tests.md", "title": "Tests", "hook": "how to run the tests", "type": "fact", "body": "GOWORK=off go test ./..."}, tc)
	if m := outcome(t, res); res.IsError || m["outcome"] != "ok" || m["version"] == "" {
		t.Fatalf("write: %s", res.Output)
	}
	// The provider key value Karya holds is refused even with no known shape.
	res, _ = w.Execute(map[string]any{"file": "k.md", "title": "K", "hook": "h", "body": "remember prov-key-value-123456"}, tc)
	if m := outcome(t, res); !res.IsError || m["code"] != "content_secret" {
		t.Fatalf("key value stored: %s", res.Output)
	}
	res, _ = r.Execute(map[string]any{"file": "tests.md"}, tc)
	if m := outcome(t, res); m["outcome"] != "ok" || m["store_kind"] != "project" || !strings.Contains(m["content"].(string), "go test") || m["updatedAt"] == "" {
		t.Fatalf("read: %s", res.Output)
	}
	res, _ = r.Execute(map[string]any{"file": "none.md"}, tc)
	if m := outcome(t, res); m["outcome"] != "not_found" {
		t.Fatalf("missing: %s", res.Output)
	}
	// A new session's prompt carries the index, after the base prompt.
	sys := e.systemFor()
	if !strings.HasPrefix(sys, "BASE") || !strings.Contains(sys, "- [Tests](tests.md) — how to run the tests") {
		t.Fatalf("system:\n%s", sys)
	}
	// ACP / exec agents keep their own memory.
	if e.memorySection(Provider{ACP: []string{"x"}}) != "" || e.memorySection(Provider{Exec: []string{"x"}}) != "" {
		t.Fatal("memory injected into an agent provider")
	}
}

func TestMemoryPinnedAndLifecycle(t *testing.T) {
	e := memEngine(t)
	srv := New("tok", nil)
	srv.SetEngine(e, nil)
	ctx := context.Background()
	p := Provider{BaseURL: "http://127.0.0.1:1", Style: tn.StyleOpenAI, Model: "m"}
	pinned := e.sessionSystem("s1", p)
	e.clients["s1"] = &sessClient{}

	// A write mid-session must not change the pinned prompt.
	w := e.memoryWriteTool()
	w.Execute(map[string]any{"file": "a.md", "title": "A", "hook": "h", "body": "b"}, toolCtx("s1", p))
	if e.sessionSystem("s1", p) != pinned {
		t.Fatal("pinned system prompt changed")
	}

	if out, err := queryMemory(srv, ctx, "s1", "pause"); err != nil || !strings.Contains(out, "paused") {
		t.Fatal(out, err)
	}
	if n := e.reminderText("s1"); !strings.Contains(n, "<karya-memory>") || !strings.Contains(n, "paused") {
		t.Fatalf("pause note: %q", n)
	}
	res, _ := w.Execute(map[string]any{"file": "b.md", "title": "B", "hook": "h", "body": "b"}, toolCtx("s1", p))
	if !res.IsError || !strings.Contains(res.Output, "paused") {
		t.Fatalf("write while paused: %s", res.Output)
	}
	// Another session is not paused.
	if res, _ := e.memoryReadTool().Execute(map[string]any{}, toolCtx("s2", p)); res.IsError {
		t.Fatalf("s2: %s", res.Output)
	}
	queryMemory(srv, ctx, "s1", "resume")
	if n := e.reminderText("s1"); !strings.Contains(n, "resumed") || !strings.Contains(n, "[A](a.md)") {
		t.Fatalf("resume re-injects the index: %q", n)
	}
	if e.reminderText("s1") != "" {
		t.Fatal("note delivered twice")
	}

	// off/on is the machine setting and reaches every live session.
	if out, err := queryMemory(srv, ctx, "s1", "off"); err != nil || !strings.Contains(out, "off") {
		t.Fatal(out, err)
	}
	if !strings.Contains(e.reminderText("s1"), "turned off") || e.memorySection(Provider{}) != "" {
		t.Fatal("off not applied")
	}
	res, _ = e.memoryReadTool().Execute(map[string]any{}, toolCtx("s1", p))
	if !res.IsError {
		t.Fatal("read while off")
	}
	queryMemory(srv, ctx, "s1", "on")
	if n := e.reminderText("s1"); !strings.Contains(n, "back on") || !strings.Contains(n, "# Memory") {
		t.Fatalf("on note: %q", n)
	}
	if out, _ := queryMemory(srv, ctx, "s1", ""); !strings.Contains(out, "auto-memory: on · dream: manual") || !strings.Contains(out, "project  1 memories") {
		t.Fatalf("status:\n%s", out)
	}
}

func TestMemoryReadOnlyGating(t *testing.T) {
	e := memEngine(t)
	ro := true
	if _, err := (memory.Edit{Target: "machine", ReadOnly: &ro}).Apply(memoryHome()); err != nil {
		t.Fatal(err)
	}
	res, _ := e.memoryWriteTool().Execute(map[string]any{"file": "a.md", "title": "A", "hook": "h", "body": "b"}, toolCtx("s1", Provider{}))
	if m := outcome(t, res); m["code"] != "read_only" {
		t.Fatalf("read-only: %s", res.Output)
	}
	// memory_write is not read-only: default mode asks before it runs.
	if !needsAsk(e.memoryWriteTool().Hints) || needsAsk(e.memoryReadTool().Hints) {
		t.Fatal("permission hints")
	}
}

// dreamLLM is a fake OpenAI-style model that answers every call with plan.
func dreamLLM(t *testing.T, plan string, calls *atomic.Int32) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), "tidy an AI coding agent") {
			t.Errorf("not the dream prompt: %.200s", raw)
		}
		var body map[string]any
		json.Unmarshal(raw, &body)
		b, _ := json.Marshal(plan)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\ndata: [DONE]\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
	}))
	t.Cleanup(s.Close)
	return s
}

func seedMemory(t *testing.T, e *Toolnexus) memory.Store {
	st, _ := memory.Find(e.memoryStores(e.memorySettings()), "")
	for i, body := range []string{"go test ./...", "use -count=1", "go test ./... -count=1", "make build", "x", "y"} {
		if _, err := st.Save(memory.Write{File: fmt.Sprintf("m%d.md", i), Title: fmt.Sprintf("M%d", i), Hook: "h", Body: body}, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func TestDreamPass(t *testing.T) {
	e := memEngine(t)
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	var calls atomic.Int32
	llm := dreamLLM(t, `Here is the plan: {"memories":[{"file":"testing.md","title":"Testing","hook":"how to run tests","type":"fact","body":"GOWORK=off go test ./... -count=1"},{"file":"m3.md","title":"M3","hook":"h","body":"make build"}],"archive":["m4.md"],"notes":"merged three test notes"}`, &calls)
	e.provider = Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}
	st := seedMemory(t, e)
	e.clients["live"] = &sessClient{}

	out, err := e.Dream(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || !strings.Contains(out, "1 files kept as they were, 1 written, 5 archived") {
		t.Fatalf("calls=%d out=%s", calls.Load(), out)
	}
	if st.Index() != "- [Testing](testing.md) — how to run tests\n- [M3](m3.md) — h" || len(st.Lint()) != 0 {
		t.Fatalf("index:\n%s\nlint %v", st.Index(), st.Lint())
	}
	if n := e.reminderText("live"); !strings.Contains(n, "consolidated") || !strings.Contains(n, "[Testing](testing.md)") {
		t.Fatalf("live session not told: %q", n)
	}

	// An agent (ACP) model cannot run the pass.
	e.provider = Provider{ACP: []string{"agent"}}
	seedMemory(t, e)
	if _, err := e.Dream(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "API model") {
		t.Fatalf("acp: %v", err)
	}
	// dream: off refuses even on request.
	off := memory.DreamOff
	memory.Edit{Target: "machine", Dream: &off}.Apply(memoryHome())
	if _, err := e.Dream(context.Background(), ""); err == nil {
		t.Fatal("dream ran while off")
	}
}

func TestIdleDreamTrigger(t *testing.T) {
	e := memEngine(t)
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	var calls atomic.Int32
	llm := dreamLLM(t, `{"memories":[{"file":"all.md","title":"All","hook":"h","body":"merged"}]}`, &calls)
	e.provider = Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}
	srv := New("tok", nil)
	seedMemory(t, e)
	srv.lastBusy = time.Now().Add(-time.Hour)

	// Default (manual): never a model call, however idle.
	if _, ran := srv.idleDream(context.Background(), e); ran || calls.Load() != 0 {
		t.Fatal("idle dream ran with the default settings")
	}
	idle := memory.DreamIdle
	memory.Edit{Target: "machine", Dream: &idle}.Apply(memoryHome())
	// A folder file cannot switch it on by itself, and can switch it off.
	os.MkdirAll(e.root+"/.karya", 0o700)
	os.WriteFile(memory.FolderFile(e.root), []byte(`{"dream":"manual"}`), 0o600)
	if _, ran := srv.idleDream(context.Background(), e); ran {
		t.Fatal("folder dream: manual ignored")
	}
	os.Remove(memory.FolderFile(e.root))
	srv.lastBusy = time.Now() // not idle long enough
	if _, ran := srv.idleDream(context.Background(), e); ran {
		t.Fatal("ran while recently busy")
	}
	srv.lastBusy = time.Now().Add(-time.Hour)
	msg, ran := srv.idleDream(context.Background(), e)
	if !ran || calls.Load() != 1 || !strings.Contains(msg, "dreamed project") {
		t.Fatalf("ran=%v calls=%d msg=%s", ran, calls.Load(), msg)
	}
	// Writes were reset and the last try recorded: no second call.
	if _, ran := srv.idleDream(context.Background(), e); ran || calls.Load() != 1 {
		t.Fatal("dreamed twice")
	}
}

func TestDreamKeepsServerBusy(t *testing.T) {
	srv := New("tok", nil)
	srv.lastBusy = time.Now().Add(-time.Hour)
	dreaming.Add(1)
	defer dreaming.Add(-1)
	if srv.IdleFor() != 0 || srv.TurnIdleFor() != 0 {
		t.Fatal("idle while a dream pass runs")
	}
}

// memoryTurnLLM: a user message containing "remember" makes the model call
// memory_write through call_tool; anything else is answered in text.
func memoryTurnLLM(t *testing.T, rec *recorder) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		w.Header().Set("Content-Type", "text/event-stream")
		if last["role"] == "user" && strings.Contains(fmt.Sprint(last["content"]), "remember") {
			args, _ := json.Marshal(map[string]any{"name": "memory_write", "arguments": map[string]any{"file": "pref.md", "title": "Pref", "hook": "user preference", "body": "likes tabs"}})
			a, _ := json.Marshal(string(args))
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"call_tool\",\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", a)
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func systemOf(b map[string]any) string {
	msgs, _ := b["messages"].([]any)
	m, _ := msgs[0].(map[string]any)
	return js(stripCache(m["content"]))
}

func lastUserText(b map[string]any) string {
	msgs, _ := b["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if m, _ := msgs[i].(map[string]any); m["role"] == "user" {
			return js(m["content"])
		}
	}
	return ""
}

// Through real turns: the pinned system prompt stays byte-identical across a
// lifecycle event, the note rides the next user message, and memory_write
// reached via call_tool sees the session (so pause applies).
func TestMemoryThroughTurns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	rec := &recorder{}
	llm := memoryTurnLLM(t, rec)
	e, _, _ := newEngine(t, Provider{BaseURL: llm.URL, Style: tn.StyleOpenAI, Model: "fake", KeyValue: "fake-key-0123456789"})
	srv := New("tok", nil)
	srv.SetEngine(e, nil)

	runTurn(t, e, "s1", "please remember I like tabs")
	st, _ := memory.Find(e.memoryStores(e.memorySettings()), "")
	if en, err := st.Read("pref.md"); err != nil || !strings.Contains(en.Body, "tabs") {
		t.Fatalf("memory_write via call_tool: %v", err)
	}
	if _, err := queryMemory(srv, context.Background(), "s1", "pause"); err != nil {
		t.Fatal(err)
	}
	st.Forget("pref.md", time.Now())
	runTurn(t, e, "s1", "remember again")
	if _, err := st.Read("pref.md"); err == nil {
		t.Fatal("write went through while paused")
	}
	bodies := rec.get()
	if len(bodies) != 4 {
		t.Fatalf("requests = %d", len(bodies))
	}
	if !strings.Contains(systemOf(bodies[0]), "# Memory") {
		t.Fatal("no memory section at session start")
	}
	for i := 1; i < len(bodies); i++ {
		if systemOf(bodies[i]) != systemOf(bodies[0]) {
			t.Fatalf("request %d: system prompt changed mid-session", i+1)
		}
	}
	if u := lastUserText(bodies[2]); !strings.Contains(u, "karya-memory") || !strings.Contains(u, "paused") || !strings.Contains(u, "remember again") {
		t.Fatalf("note not in the next user message: %s", u)
	}
	if strings.Contains(lastUserText(bodies[0]), "karya-memory") {
		t.Fatal("note before any event")
	}
	last := js(bodies[3]["messages"])
	if !strings.Contains(last, "paused") {
		t.Fatal("paused refusal not returned to the model")
	}
}
