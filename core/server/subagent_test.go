package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// subagentProvider: the parent delegates to task; the child (recognised by
// its system prompt) runs bash, then reports; the parent then finishes.
func subagentProvider(t *testing.T, childBash string, parentTasks ...string) *httptest.Server {
	if len(parentTasks) == 0 {
		parentTasks = []string{"look around"}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		child := strings.Contains(fmt.Sprint(sys["content"]), "Karya sub-agent")
		afterTool := last["role"] == "tool"
		send := func(tool, args, text string) {
			if body["stream"] != true {
				w.Header().Set("Content-Type", "application/json")
				if tool != "" {
					a, _ := json.Marshal(args)
					fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c-%s","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`, tool, tool, a)
					return
				}
				b, _ := json.Marshal(text)
				fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, b)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if tool != "" {
				a, _ := json.Marshal(args)
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"c-%s\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", tool, tool, a)
			} else {
				b, _ := json.Marshal(text)
				fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", b)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
		switch {
		case child && !afterTool:
			cmd := childBash
			if cmd == "" { // echo the child's own prompt, so results show whose they are
				first, _ := msgs[1].(map[string]any)
				b, _ := json.Marshal(map[string]string{"command": "echo child-" + fmt.Sprint(first["content"])})
				cmd = string(b)
			}
			send("bash", cmd, "")
		case child:
			send("", "", "CHILD-REPORT")
		case strings.HasPrefix(fmt.Sprint(last["content"]), "[background task"):
			send("", "", "parent heard: "+fmt.Sprint(last["content"]))
		case !afterTool && len(parentTasks) > 1:
			// Several task calls in one message: the loop runs them concurrently.
			w.Header().Set("Content-Type", "text/event-stream")
			var calls []string
			for i, p := range parentTasks {
				a, _ := json.Marshal(fmt.Sprintf(`{"prompt":%q}`, p))
				calls = append(calls, fmt.Sprintf(`{"index":%d,"id":"task-%s","type":"function","function":{"name":"task","arguments":%s}}`, i, p, a))
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[%s]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", strings.Join(calls, ","))
		case !afterTool && strings.HasPrefix(parentTasks[0], "BG:"):
			a, _ := json.Marshal(map[string]any{"prompt": parentTasks[0][3:], "run_in_background": true})
			send("task", string(a), "")
		case !afterTool:
			a, _ := json.Marshal(map[string]string{"prompt": parentTasks[0]})
			send("task", string(a), "")
		default:
			out, _ := last["content"].(string)
			send("", "", "parent saw: "+out)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func startSub(t *testing.T, childBash string, parentTasks ...string) *harness {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")
	prov := subagentProvider(t, childBash, parentTasks...)
	root := t.TempDir()
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	cfg := loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil)
	eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: prov.URL, Style: tn.StyleOpenAI, Model: "fake", KeyEnv: "OPENAI_API_KEY"}, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	return &harness{srv: s, addr: ln.Addr().String(), store: st, root: root}
}

func TestSubagentRunsUnderParentGateAndReports(t *testing.T) {
	h := startSub(t, `{"command":"echo from-child"}`)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate"})
	var taskCall, childCall, childRes *wire.Frame
	var text string
	for {
		f := c.recv()
		switch {
		case f.Kind == wire.KindToolCall && f.Tool == "task":
			taskCall = &f
		case f.Kind == wire.KindToolCall && f.Parent != "":
			childCall = &f
		case f.Kind == wire.KindToolResult && f.Parent != "":
			childRes = &f
		case f.Kind == wire.KindAsk:
			// The child's bash goes through the parent's permission gate.
			if !strings.Contains(f.Question, "bash") {
				t.Fatalf("unexpected ask %+v", f)
			}
			c.send(wire.Frame{Kind: wire.KindAnswer, Session: f.Session, Turn: f.Turn, ID: f.ID, Answer: AllowOnce})
		case f.Kind == wire.KindText:
			text += f.Text
		}
		if f.Kind == wire.KindDone {
			if f.Status != wire.StatusOK {
				t.Fatalf("done %+v", f)
			}
			break
		}
	}
	if taskCall == nil || childCall == nil || childRes == nil {
		t.Fatalf("task=%v childCall=%v childRes=%v", taskCall, childCall, childRes)
	}
	if childCall.Parent != taskCall.ID || childCall.Tool != "bash" || !strings.Contains(childRes.Output, "from-child") {
		t.Fatalf("child call %+v result %+v (task id %s)", childCall, childRes, taskCall.ID)
	}
	if !strings.Contains(text, "CHILD-REPORT") {
		t.Fatalf("parent did not get the child's report: %q", text)
	}
}

func TestSubagentCancelledWithParent(t *testing.T) {
	h := startSub(t, `{"command":"sleep 30"}`)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate", Mode: ModeBypass})
	for {
		f := c.recv()
		if f.Kind == wire.KindToolCall && f.Parent != "" { // the child's sleep started
			break
		}
	}
	start := time.Now()
	c.send(wire.Frame{Kind: wire.KindCancel})
	for {
		f := c.recv()
		if f.Kind == wire.KindDone {
			if f.Status != wire.StatusCancelled {
				t.Fatalf("done %+v", f)
			}
			break
		}
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("cancel through the sub-agent took %v", el)
	} else {
		t.Logf("cancel through sub-agent: %v", el)
	}
}

func TestParallelSubagentsKeepTheirOwnParent(t *testing.T) {
	h := startSub(t, "", "alpha", "beta")
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "two at once", Mode: ModeBypass})
	parentOf := map[string]string{} // child output -> parent id
	for {
		f := c.recv()
		if f.Kind == wire.KindToolResult && f.Parent != "" {
			parentOf[strings.TrimSpace(f.Output)] = f.Parent
		}
		if f.Kind == wire.KindDone {
			if f.Status != wire.StatusOK {
				t.Fatalf("done %+v", f)
			}
			break
		}
	}
	for _, p := range []string{"alpha", "beta"} {
		got := ""
		for out, par := range parentOf {
			if strings.Contains(out, "child-"+p) {
				got = par
			}
		}
		if got != "task-"+p {
			t.Fatalf("child %s filed under %q (all: %v)", p, got, parentOf)
		}
	}
}

// TestBackgroundSubagentReportsLater: run_in_background returns at once, the
// parent turn ends, and the child's report later starts a new turn. In
// default mode the child cannot ask, so its bash is refused, not hung.
func TestBackgroundSubagentReportsLater(t *testing.T) {
	h := startSub(t, `{"command":"echo from-child"}`, "BG:look around")
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate"})
	var text string
	dones := 0
	deadline := time.After(20 * time.Second)
	for dones < 2 {
		select {
		case <-deadline:
			t.Fatalf("only %d turns finished; text %q", dones, text)
		default:
		}
		f := c.recv()
		switch f.Kind {
		case wire.KindAsk:
			t.Fatalf("background child asked the user: %+v", f)
		case wire.KindToolResult:
			if f.Tool == "task" && !strings.Contains(f.Output, "Started background task") {
				t.Fatalf("task did not return at once: %q", f.Output)
			}
		case wire.KindText:
			text += f.Text
		case wire.KindDone:
			dones++
		}
	}
	if !strings.Contains(text, "parent heard: [background task bg-") || !strings.Contains(text, "CHILD-REPORT") {
		t.Fatalf("report never reached the parent: %q", text)
	}
}
