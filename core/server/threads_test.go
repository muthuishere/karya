package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

type recordedReq struct {
	Model    string
	Messages []map[string]any
	Tools    []string
}

func newRecordingProvider(t *testing.T, handler func(req recordedReq, w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]recordedReq, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(raw, &body)
		rec := recordedReq{Model: body.Model, Messages: body.Messages}
		for _, td := range body.Tools {
			rec.Tools = append(rec.Tools, td.Function.Name)
		}
		mu.Lock()
		reqs = append(reqs, rec)
		mu.Unlock()
		if handler != nil {
			handler(rec, w, r)
			return
		}
		writeOpenAISSEText(w, fmt.Sprintf("reply from %s (msgs=%d)", rec.Model, len(rec.Messages)))
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs, &mu
}

func writeOpenAISSEText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	b, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", b)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func writeOpenAISSEToolCall(w http.ResponseWriter, id, name string, args map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	ab, _ := json.Marshal(args)
	argStr, _ := json.Marshal(string(ab))
	fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", id, name, argStr)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func callTool(t *testing.T, e *Toolnexus, name string, args map[string]any, session string) tn.ToolResult {
	t.Helper()
	tl, ok := e.Toolkit().Get(name)
	if !ok {
		t.Fatalf("tool %q not registered", name)
	}
	ti := &turnInfo{
		p:       e.provider,
		session: session,
		h:       TurnHooks{Mode: ModeBypass},
	}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	res, err := tl.Execute(args, &tn.ToolContext{Ctx: ctx, CallID: "call-" + name})
	if err != nil {
		t.Fatalf("tool %s returned error: %v", name, err)
	}
	return res
}

func TestThreadsSpawnTwoDifferentModelsAndHarnesses(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")

	srvA, reqsA, muA := newRecordingProvider(t, nil)
	srvB, reqsB, muB := newRecordingProvider(t, nil)

	root := t.TempDir()
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{
		BaseURL: srvA.URL, Style: tn.StyleOpenAI, Model: "alpha-model", KeyEnv: "OPENAI_API_KEY",
	}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	reg := &providers.Registry{
		Model: "provA/alpha-model",
		P: map[string]*providers.Provider{
			"provA": {
				ID: "provA", Kind: providers.KindHTTP, Style: string(tn.StyleOpenAI),
				BaseURL: srvA.URL, NoKey: true, Default: "alpha-model",
				Models: map[string]providers.Model{"alpha-model": {}},
			},
			"provB": {
				ID: "provB", Kind: providers.KindHTTP, Style: string(tn.StyleOpenAI),
				BaseURL: srvB.URL, NoKey: true, Default: "beta-model",
				Models: map[string]providers.Model{"beta-model": {}},
			},
		},
	}
	if err := eng.UseRegistry(reg, "provA/alpha-model"); err != nil {
		t.Fatal(err)
	}

	sess := "sess-multi"
	res1 := callTool(t, eng, "thread_spawn", map[string]any{
		"name":       "reviewer",
		"agent":      "explore",
		"model":      "provA/alpha-model",
		"harness":    "standard",
		"background": false,
		"prompt":     "inspect alpha",
	}, sess)
	if res1.IsError {
		t.Fatalf("spawn 1 failed: %s", res1.Output)
	}
	if !strings.Contains(res1.Output, "alpha-model") || !strings.Contains(res1.Output, "harness=standard") {
		t.Fatalf("unexpected spawn 1 output: %s", res1.Output)
	}

	res2 := callTool(t, eng, "thread_spawn", map[string]any{
		"name":       "builder",
		"agent":      "general",
		"model":      "provB/beta-model",
		"harness":    "freehand",
		"background": false,
		"prompt":     "build beta",
	}, sess)
	if res2.IsError {
		t.Fatalf("spawn 2 failed: %s", res2.Output)
	}
	if !strings.Contains(res2.Output, "beta-model") || !strings.Contains(res2.Output, "harness=freehand") {
		t.Fatalf("unexpected spawn 2 output: %s", res2.Output)
	}

	muA.Lock()
	gotA := append([]recordedReq(nil), (*reqsA)...)
	muA.Unlock()
	muB.Lock()
	gotB := append([]recordedReq(nil), (*reqsB)...)
	muB.Unlock()

	if len(gotA) != 1 || gotA[0].Model != "alpha-model" {
		t.Fatalf("provA requests = %+v", gotA)
	}
	if len(gotB) != 1 || gotB[0].Model != "beta-model" {
		t.Fatalf("provB requests = %+v", gotB)
	}
	// A freehand thread gets freehandThreadTools, nothing else.
	if !slices.Equal(gotB[0].Tools, freehandThreadTools) {
		t.Fatalf("freehand thread offers %v, want exactly %v (standard thread: %v)", gotB[0].Tools, freehandThreadTools, gotA[0].Tools)
	}

	listRes := callTool(t, eng, "thread_list", map[string]any{}, sess)
	if listRes.IsError {
		t.Fatalf("thread_list error: %s", listRes.Output)
	}
	if !strings.Contains(listRes.Output, "reviewer") || !strings.Contains(listRes.Output, "builder") {
		t.Fatalf("thread_list missing spawned threads: %s", listRes.Output)
	}
	if !strings.Contains(listRes.Output, "provA/alpha-model") || !strings.Contains(listRes.Output, "provB/beta-model") {
		t.Fatalf("thread_list missing models: %s", listRes.Output)
	}

	// Manifest must be persisted on disk.
	mfPath := filepath.Join(root, ".karya", "sessions", sess, "threads", "manifest.json")
	if _, err := os.Stat(mfPath); err != nil {
		t.Fatalf("manifest not persisted at %s: %v", mfPath, err)
	}
}

func TestThreadSendRetainsHistoryAcrossTurns(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")

	srv, reqs, mu := newRecordingProvider(t, func(rec recordedReq, w http.ResponseWriter, _ *http.Request) {
		// Echo back whether prior turn's token is visible in the message history.
		var joined strings.Builder
		for _, m := range rec.Messages {
			fmt.Fprintf(&joined, "%v:%v\n", m["role"], m["content"])
		}
		all := joined.String()
		if strings.Contains(all, "what was the code") && strings.Contains(all, "BLUE-42") {
			writeOpenAISSEText(w, "The code was BLUE-42.")
			return
		}
		writeOpenAISSEText(w, "Noted BLUE-42.")
	})

	root := t.TempDir()
	sessDir := filepath.Join(root, ".karya", "sessions")
	st, err := transcript.Open(sessDir, transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{
		BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY",
	}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	sess := "sess-history"
	r1 := callTool(t, eng, "thread_spawn", map[string]any{
		"name":       "memory-worker",
		"background": false,
		"prompt":     "remember secret code BLUE-42",
	}, sess)
	if r1.IsError || !strings.Contains(r1.Output, "Noted BLUE-42.") {
		t.Fatalf("turn 1 = %+v", r1)
	}

	// Simulate reload across coordinator turns / server restart by clearing in-memory thread cache.
	eng.threadMgr().mu.Lock()
	eng.threadMgr().sessions = map[string]*sessionThreads{}
	eng.threadMgr().mu.Unlock()

	r2 := callTool(t, eng, "thread_send", map[string]any{
		"thread":     "memory-worker",
		"background": false,
		"prompt":     "what was the code?",
	}, sess)
	if r2.IsError || !strings.Contains(r2.Output, "The code was BLUE-42.") {
		t.Fatalf("turn 2 did not retain history: %+v", r2)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*reqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(*reqs))
	}
	// Turn 2 must have system + user1 + assistant1 + user2 (>= 4 messages).
	if len((*reqs)[1].Messages) < 4 {
		t.Fatalf("turn 2 messages = %+v, expected >= 4 messages with prior history", (*reqs)[1].Messages)
	}

	// Verify transcript is stored under <sessDir>/<sess>/threads/<id>.jsonl and excluded from store.List().
	metas := eng.Threads(sess)
	if len(metas) != 1 || metas[0].Turns != 2 {
		t.Fatalf("metas = %+v", metas)
	}
	logPath := filepath.Join(sessDir, sess, "threads", metas[0].ID+".jsonl")
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("thread transcript missing at %s: %v", logPath, err)
	}
	topSessions, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(topSessions) != 0 {
		t.Fatalf("thread transcript leaked into top-level st.List(): %+v", topSessions)
	}
}

func TestThreadInterruptPreservesHistoryAndArchive(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")

	startedSlow := make(chan struct{}, 1)
	srv, _, _ := newRecordingProvider(t, func(rec recordedReq, w http.ResponseWriter, r *http.Request) {
		last := fmt.Sprint(rec.Messages[len(rec.Messages)-1]["content"])
		if strings.Contains(last, "SLOW-TURN") {
			select {
			case startedSlow <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		var all strings.Builder
		for _, m := range rec.Messages {
			fmt.Fprintf(&all, "%v ", m["content"])
		}
		if strings.Contains(last, "check-memory") {
			if strings.Contains(all.String(), "FIRST-FACT") {
				writeOpenAISSEText(w, "STILL-REMEMBER-FIRST-FACT")
			} else {
				writeOpenAISSEText(w, "FORGOT")
			}
			return
		}
		writeOpenAISSEText(w, "SAVED-FIRST-FACT")
	})

	root := t.TempDir()
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{
		BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY",
	}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	sess := "sess-int"
	r1 := callTool(t, eng, "thread_spawn", map[string]any{
		"name":       "worker",
		"background": false,
		"prompt":     "remember FIRST-FACT",
	}, sess)
	if r1.IsError {
		t.Fatalf("spawn: %s", r1.Output)
	}

	// Start a slow turn in the background.
	rbg := callTool(t, eng, "thread_send", map[string]any{
		"thread":     "worker",
		"prompt":     "SLOW-TURN",
		"background": true,
	}, sess)
	if rbg.IsError {
		t.Fatalf("background send: %s", rbg.Output)
	}
	select {
	case <-startedSlow:
	case <-time.After(5 * time.Second):
		t.Fatal("background thread never reached provider")
	}

	// Interrupt the running thread.
	rint := callTool(t, eng, "thread_interrupt", map[string]any{"thread": "worker"}, sess)
	if rint.IsError || !strings.Contains(rint.Output, "Interrupted") {
		t.Fatalf("interrupt = %+v", rint)
	}

	// Thread should now be idle and still remember FIRST-FACT.
	r3 := callTool(t, eng, "thread_send", map[string]any{
		"thread":     "worker",
		"background": false,
		"prompt":     "check-memory",
	}, sess)
	if r3.IsError || !strings.Contains(r3.Output, "STILL-REMEMBER-FIRST-FACT") {
		t.Fatalf("after interrupt send = %+v", r3)
	}

	// Read transcript tail.
	rread := callTool(t, eng, "thread_read", map[string]any{"thread": "worker", "tail": 2}, sess)
	if rread.IsError || !strings.Contains(rread.Output, "STILL-REMEMBER-FIRST-FACT") {
		t.Fatalf("thread_read = %+v", rread)
	}

	// Archive the thread.
	rarch := callTool(t, eng, "thread_archive", map[string]any{"thread": "worker"}, sess)
	if rarch.IsError || !strings.Contains(rarch.Output, "Archived") {
		t.Fatalf("thread_archive = %+v", rarch)
	}

	// Sending to an archived thread must fail.
	rafter := callTool(t, eng, "thread_send", map[string]any{"thread": "worker", "prompt": "hello"}, sess)
	if !rafter.IsError || !strings.Contains(rafter.Output, "archived") {
		t.Fatalf("send to archived thread should fail, got: %+v", rafter)
	}

	// Reading an archived thread still works (transcript preserved).
	rreadArch := callTool(t, eng, "thread_read", map[string]any{"thread": "worker"}, sess)
	if rreadArch.IsError || !strings.Contains(rreadArch.Output, "status=archived") || !strings.Contains(rreadArch.Output, "STILL-REMEMBER-FIRST-FACT") {
		t.Fatalf("read archived thread = %+v", rreadArch)
	}
}

func TestThreadsEndToEndWireFrameAndQuery(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		isChild := strings.Contains(fmt.Sprint(sys["content"]), "Karya sub-agent")
		afterTool := last["role"] == "tool"

		switch {
		case isChild && !afterTool:
			writeOpenAISSEToolCall(w, "c-bash", "bash", map[string]any{"command": "echo from-thread"})
		case isChild:
			writeOpenAISSEText(w, "THREAD-DONE")
		case !afterTool:
			writeOpenAISSEToolCall(w, "c-spawn", "thread_spawn", map[string]any{
				"name":       "spec-worker",
				"background": false,
				"prompt":     "run a quick echo",
			})
		default:
			writeOpenAISSEText(w, "coordinator saw: "+fmt.Sprint(last["content"]))
		}
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{
		BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY",
	}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); _ = st.Close() })

	h := &harness{srv: s, addr: ln.Addr().String(), store: st, root: root}
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "spawn a worker", Mode: ModeBypass})

	var sawThreadID string
	var text string
	var sess string
	for {
		f := c.recv()
		if f.Session != "" {
			sess = f.Session
		}
		if f.ThreadID != "" {
			sawThreadID = f.ThreadID
		}
		if f.Kind == wire.KindText && f.ThreadID == "" {
			text += f.Text
		}
		if f.Kind == wire.KindDone {
			if f.Status != wire.StatusOK {
				t.Fatalf("done = %+v", f)
			}
			break
		}
	}
	if sawThreadID == "" {
		t.Fatal("expected child frames to carry non-empty ThreadID")
	}
	if !strings.Contains(text, "THREAD-DONE") {
		t.Fatalf("coordinator did not receive thread reply: %q", text)
	}

	// Query "threads" over the wire.
	seq := c.send(wire.Frame{Kind: wire.KindQuery, Query: "threads", Session: sess})
	qres := c.recv()
	if qres.Kind != wire.KindResult || qres.ReplyTo != seq || qres.IsError {
		t.Fatalf("threads query = %+v", qres)
	}
	if !strings.Contains(qres.Output, sawThreadID) || !strings.Contains(qres.Output, "spec-worker") || !strings.Contains(qres.Output, "status=idle") {
		t.Fatalf("unexpected threads query output: %q", qres.Output)
	}
}

// A thread asked for the codemode harness is refused, never run as a
// standard thread that reports harness=codemode.
func TestThreadSpawnRefusesCodeMode(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")
	srv, reqs, mu := newRecordingProvider(t, nil)
	root := t.TempDir()
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "m", KeyEnv: "OPENAI_API_KEY"}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	res := callTool(t, eng, "thread_spawn", map[string]any{"name": "c", "prompt": "what is 1 + 1", "harness": "codemode", "background": false}, "sess-cm")
	if !res.IsError || !strings.Contains(res.Output, "codemode") {
		t.Fatalf("thread_spawn harness=codemode = %+v, want a refusal that names codemode", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*reqs) != 0 {
		t.Fatalf("a refused thread made %d request(s)", len(*reqs))
	}
}
