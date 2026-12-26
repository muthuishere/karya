package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// fakeACPState is the failing half of the fake ACP agent, keyed on a word in
// the prompt. Like a real agent it runs one prompt at a time: one that failed
// with WORKFAIL or was never ended stays registered, and the next is refused.
type fakeACPState struct {
	active    json.RawMessage // the prompt still registered, if any
	cancelled bool            // end it when session/cancel arrives
}

func fakeUpdate(out *json.Encoder, update map[string]any) {
	out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "acp-1", "update": update}})
}

func fakeSay(out *json.Encoder, text string) {
	fakeUpdate(out, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
}

func fakeWork(out *json.Encoder) {
	fakeSay(out, "partial answer. ")
	fakeUpdate(out, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c1", "title": "edit notes.txt", "kind": "edit", "rawInput": map[string]any{"path": "notes.txt"}})
	fakeUpdate(out, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "completed",
		"content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "wrote 3 lines"}}}})
	fakeUpdate(out, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "c2", "title": "run tests", "kind": "execute"})
}

// prompt handles a scripted prompt; false = answer it the ordinary way.
func (st *fakeACPState) prompt(out *json.Encoder, id json.RawMessage, full, last string) bool {
	reply := func(result map[string]any) { out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
	fail := func(msg string) {
		out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": msg}})
	}
	end := func(text string) { fakeSay(out, text); reply(map[string]any{"stopReason": "end_turn"}) }
	if st.active != nil {
		fail("Session already has an active ACP prompt: " + string(st.active))
		return true
	}
	switch {
	case strings.HasPrefix(last, "WORKFAIL"):
		fakeWork(out)
		st.active = id
		fail("Internal error: Failed query")
	case strings.HasPrefix(last, "HANG"): // ignores session/cancel
		fakeWork(out)
		st.active = id
	case strings.HasPrefix(last, "CANCELOK"):
		fakeWork(out)
		st.active, st.cancelled = id, true
	case strings.HasPrefix(last, "HISTORY"):
		end(fmt.Sprintf("pid=%d carried=%v", os.Getpid(), strings.Contains(full, "wrote 3 lines")))
	case strings.HasPrefix(last, "PID"):
		end(fmt.Sprintf("pid=%d", os.Getpid()))
	case strings.HasPrefix(last, "SLOW"):
		time.Sleep(600 * time.Millisecond)
		end("slow done")
	default:
		return false
	}
	return true
}

func (st *fakeACPState) cancel(out *json.Encoder) {
	if st.active == nil || !st.cancelled {
		return
	}
	out.Encode(map[string]any{"jsonrpc": "2.0", "id": st.active, "result": map[string]any{"stopReason": "cancelled"}})
	st.active, st.cancelled = nil, false
}
