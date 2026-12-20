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
	"unicode/utf8"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestCapOutputTable(t *testing.T) {
	oneLine := strings.Repeat("x", 3_000_000)
	many := strings.Repeat("line of fake output\n", 10_000) // 200 KB of short lines
	for _, c := range []struct {
		name string
		in   string
		want bool
	}{
		{"small", "a\nb\n", false},
		{"one huge line", oneLine, true},
		{"many lines", many, true},
		{"line at the cap", strings.Repeat("y", maxToolLine), false},
		{"multibyte line", strings.Repeat("é", maxToolLine), true},
	} {
		out, ok := capOutput(c.in, maxToolBytes)
		if ok != c.want {
			t.Fatalf("%s: clipped=%v", c.name, ok)
		}
		if !ok {
			if out != c.in {
				t.Fatalf("%s: changed", c.name)
			}
			continue
		}
		if len(out) > maxToolBytes || !utf8.ValidString(out) {
			t.Fatalf("%s: %d bytes, valid=%v", c.name, len(out), utf8.ValidString(out))
		}
		for _, l := range strings.Split(out, "\n") {
			if len(l) > maxToolLine {
				t.Fatalf("%s: a %d-byte line kept", c.name, len(l))
			}
		}
		if again, ok := capOutput(out, maxToolBytes); ok || again != out {
			t.Fatalf("%s: capping twice changed it", c.name)
		}
	}
	out, _ := capOutput(oneLine, maxToolBytes)
	if !strings.Contains(out, "…[line clipped, 3000000 chars]") {
		t.Fatalf("no line marker: %q", out[len(out)-80:])
	}
	out, _ = capOutput(many, maxToolBytes)
	if !strings.HasPrefix(out, "line of fake output\n") || !strings.HasSuffix(out, "line of fake output\n") ||
		!strings.Contains(out, "bytes dropped. Narrow the call") || !strings.Contains(out, "limit") {
		t.Fatalf("head, tail or note missing")
	}
}

// Media parts and metadata pass through a cap untouched.
func TestCapResultKeepsParts(t *testing.T) {
	r := tn.ToolResult{Output: strings.Repeat("z", 3_000_000), Parts: []tn.ContentPart{{Type: tn.PartImage, MimeType: "image/png", Data: strings.Repeat("A", 200_000)}},
		Metadata: map[string]any{"k": "v"}}
	ov := capResult(nil, r)
	if ov == nil || len(ov.Result.Output) > maxToolBytes {
		t.Fatal("not capped")
	}
	if len(ov.Result.Parts) != 1 || ov.Result.Parts[0].Data != r.Parts[0].Data || ov.Result.Metadata["k"] != "v" {
		t.Fatal("parts or metadata changed")
	}
	if capResult(nil, tn.ToolResult{Output: "short"}) != nil {
		t.Fatal("a short result was overridden")
	}
}

// hugeLLM calls the fake "huge" tool once, then answers.
func hugeLLM(t *testing.T, rec *recorder) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		msgs, _ := body["messages"].([]any)
		last, _ := msgs[len(msgs)-1].(map[string]any)
		w.Header().Set("Content-Type", "text/event-stream")
		if last["role"] == "user" {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"huge\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func hugeTool() tn.Tool {
	return tn.Tool{Name: "huge", Description: "returns a fake 3 MB line", InputSchema: tn.JSONSchema{"type": "object"},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: "fake.json:1:" + strings.Repeat("q", 3_000_000)}, nil
		}}
}

// A tool that returns 3 MB on one line reaches the model capped.
func TestHugeToolResultCappedBeforeHistory(t *testing.T) {
	ctxHome(t)
	rec := &recorder{}
	llm := hugeLLM(t, rec)
	e, _ := ctxEngineAt(t, t.TempDir(), t.TempDir(), ctxProvider(llm.URL))
	e.Toolkit().Register(hugeTool())
	runTurn(t, e, "s1", "call the huge tool")
	bodies := rec.get()
	if len(bodies) != 2 {
		t.Fatalf("requests %d", len(bodies))
	}
	tools := msgTexts(bodies[1], "tool")
	if len(tools) != 1 || len(tools[0]) > maxToolBytes || !strings.Contains(tools[0], "…[line clipped, 3000012 chars]") {
		t.Fatalf("tool result %d bytes", len(strings.Join(tools, "")))
	}
	if b, _ := json.Marshal(bodies[1]); len(b) > 200_000 {
		t.Fatalf("request is %d bytes", len(b))
	}
}

// Sub-agents have their own AfterTool chain: it caps too, before the result
// is reported or seen by hooks, with and without a turn to answer to.
func TestSubagentToolResultCapped(t *testing.T) {
	ctxHome(t)
	e, _ := ctxEngineAt(t, t.TempDir(), t.TempDir(), ctxProvider("http://127.0.0.1:1"))
	var reported []ChildEvent
	ti := &turnInfo{h: TurnHooks{OnChild: func(c ChildEvent) { reported = append(reported, c) }}, session: "s1"}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	big := tn.ToolResult{Output: strings.Repeat("w", 3_000_000)}
	for _, tc := range []*tn.ToolContext{{Ctx: ctx, CallID: "task-1"}, nil} {
		o := e.childOptionsAs("general", tc)
		ov, err := o.Hooks.AfterTool(ctx, tn.AfterToolEvent{Name: "bash", Result: big, ID: "c1"})
		if err != nil || ov == nil || ov.Result == nil || len(ov.Result.Output) > maxToolBytes {
			t.Fatalf("child result not capped (turn=%v)", tc != nil)
		}
	}
	if len(reported) != 1 || len(reported[0].Output) > maxToolBytes {
		t.Fatalf("reported %d events", len(reported))
	}
}

// overflowLLM rejects, as a context overflow, any request holding a message
// over maxMsg bytes. A summary call (not streamed) gets a fake summary; a
// prompt asking to "call the" tool gets a call to tool; anything else "done".
func overflowLLM(t *testing.T, rec *recorder, maxMsg int, tool string) (*httptest.Server, *int) {
	overflows := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, _ := rec.add(raw)
		msgs, _ := body["messages"].([]any)
		for _, m := range msgs {
			if b, _ := json.Marshal(m); len(b) > maxMsg {
				*overflows++
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":{"message":"This model's maximum context length is exceeded","code":"context_length_exceeded"}}`)
				return
			}
		}
		last, _ := msgs[len(msgs)-1].(map[string]any)
		if body["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"fake summary"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if last["role"] == "user" && strings.Contains(fmt.Sprint(last["content"]), "call the") {
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", tool)
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, overflows
}

// largestMsg is the size of the biggest message in a request body.
func largestMsg(b map[string]any) int {
	n := 0
	msgs, _ := b["messages"].([]any)
	for _, m := range msgs {
		raw, _ := json.Marshal(m)
		n = max(n, len(raw))
	}
	return n
}

// A tool result under the cap but too big for the provider: the overflow
// clips it (the summary call gets the clipped copy) and folds it into a
// summary, so the same turn is re-sent and succeeds. Before, the compactor
// left it to the summary call, which overflowed too: "0 reactive
// compaction(s) did not make the prompt fit".
func TestOverflowClipsBigToolResult(t *testing.T) {
	ctxHome(t)
	rec := &recorder{}
	llm, overflows := overflowLLM(t, rec, 30_000, "big")
	e, _ := ctxEngineAt(t, t.TempDir(), t.TempDir(), ctxProvider(llm.URL))
	e.Toolkit().Register(tn.Tool{Name: "big", Description: "returns 40 KB of fake lines", InputSchema: tn.JSONSchema{"type": "object"},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{Output: strings.Repeat("fake result line\n", 2_400)}, nil
		}})
	runTurn(t, e, "s1", "call the big tool")
	if *overflows != 1 {
		t.Fatalf("overflows %d", *overflows)
	}
	bodies := rec.get()
	last := bodies[len(bodies)-1]
	if largestMsg(last) > 30_000 || !strings.Contains(js(last["messages"]), "fake summary") {
		t.Fatalf("re-sent request: largest message %d", largestMsg(last))
	}
	summaries := 0
	for _, b := range bodies {
		if b["stream"] != true {
			summaries++
			if largestMsg(b) > 30_000 {
				t.Fatal("the summary call carried the unclipped result")
			}
		}
	}
	if summaries != 1 {
		t.Fatalf("summary calls %d", summaries)
	}
}

// A session whose saved history already holds a 3 MB tool result (saved
// before the cap) is not wedged: the next prompt goes out with it clipped.
func TestStoredHugeToolResultRecovers(t *testing.T) {
	ctxHome(t)
	rec := &recorder{}
	llm, overflows := overflowLLM(t, rec, 1_000_000, "none")
	e, _ := ctxEngineAt(t, t.TempDir(), t.TempDir(), ctxProvider(llm.URL))
	runTurn(t, e, "s1", "hello")
	msgs, _ := e.store.Get("s1")
	msgs = append(msgs,
		map[string]any{"role": "user", "content": "search the folder"},
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "call-9", "type": "function",
			"function": map[string]any{"name": "grep", "arguments": `{"pattern":"FAKE"}`}}}},
		map[string]any{"role": "tool", "tool_call_id": "call-9", "content": ".karya/prompts/fake.json:1:" + strings.Repeat("s", 3_000_000)},
		map[string]any{"role": "assistant", "content": "that was big"})
	if err := e.store.Save("s1", msgs); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "carry on")
	runTurn(t, e, "s1", "and again")
	if *overflows != 0 {
		t.Fatalf("overflows %d", *overflows)
	}
	for _, b := range rec.get()[1:] {
		if n := largestMsg(b); n > maxToolBytes+1_000 {
			t.Fatalf("a %d-byte message was sent", n)
		}
	}
}

// clipHistory cuts text only, in both message shapes, and never an image.
func TestClipHistoryShapes(t *testing.T) {
	big := strings.Repeat("t", 100_000)
	img := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": strings.Repeat("A", 100_000)}}
	msgs := []any{
		map[string]any{"role": "system", "content": big},
		map[string]any{"role": "user", "content": big},
		map[string]any{"role": "tool", "content": big},
		map[string]any{"role": "tool", "content": []any{map[string]any{"type": "text", "text": big}, img}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1",
			"content": []any{map[string]any{"type": "text", "text": big}, img}}}},
	}
	before := js(msgs)
	out, ok := clipHistory(msgs, 10_000)
	if !ok || js(msgs) != before {
		t.Fatal("not clipped, or changed in place")
	}
	if js(out[0]) != js(msgs[0]) || js(out[1]) != js(msgs[1]) {
		t.Fatal("system or user text was clipped")
	}
	for _, i := range []int{2, 3, 4} {
		if s := js(out[i]); len(s) > 10_000+250_000 || strings.Count(s, strings.Repeat("A", 100_000)) != min(i-2, 1) {
			t.Fatalf("message %d: %d bytes", i, len(s))
		}
		if strings.Contains(js(out[i]), big) {
			t.Fatalf("message %d kept the big text", i)
		}
	}
	if again, ok := clipHistory(out, 10_000); ok || js(again) != js(out) {
		t.Fatal("clipping twice changed it")
	}
}
