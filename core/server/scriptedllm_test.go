package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// llmReply is one scripted model answer: text, one tool call, or both.
type llmReply struct {
	text string
	tool string
	args map[string]any
	cut  bool   // stopped at the output limit
	raw  string // Anthropic stream: the tool arguments as sent, whole or not
	// What the provider reports. in excludes the cache, as Anthropic counts;
	// the OpenAI dialect sends in+read+write as prompt_tokens.
	in, out, read, write int
}

// llmCall is one request a scriptedLLM got.
type llmCall struct {
	body   map[string]any
	stream bool
	system string // the system prompt, in either dialect
	model  string
}

func (c llmCall) messages() string { return js(c.body["messages"]) }

// scriptedLLM is a model provider in either dialect, streamed or not. It answers
// with script(call) and refuses, with a 400, what the real APIs refuse: a
// tool call without its result right after it, and on Anthropic also a system
// message in the list, an empty text block and tools missing from a
// conversation that used them.
type scriptedLLM struct {
	*httptest.Server
	style tn.ClientStyle
	mu    sync.Mutex
	calls []llmCall
	bad   []string
}

func newScriptedLLM(t *testing.T, style tn.ClientStyle, script func(c llmCall, n int) llmReply) *scriptedLLM {
	t.Helper()
	f := &scriptedLLM{style: style}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var c llmCall
		if json.Unmarshal(raw, &c.body) != nil {
			http.Error(w, "not JSON", http.StatusBadRequest)
			return
		}
		c.stream = c.body["stream"] == true
		c.model, _ = c.body["model"].(string)
		c.system = systemPromptOf(style, c.body)
		why := invalidRequest(style, c.body)
		f.mu.Lock()
		f.calls = append(f.calls, c)
		n := len(f.calls)
		if why != "" {
			f.bad = append(f.bad, why)
		}
		f.mu.Unlock()
		if why != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":%s}}`, js(why))
			return
		}
		rp := script(c, n)
		id := fmt.Sprintf("call_%d", n)
		if style == tn.StyleAnthropic {
			serveAnthropic(w, c.stream, id, rp)
		} else {
			serveOpenAI(w, c.stream, id, rp)
		}
	}))
	t.Cleanup(func() {
		f.Close()
		if len(f.bad) > 0 {
			t.Errorf("the provider would refuse %d requests: %s", len(f.bad), strings.Join(f.bad, "; "))
		}
	})
	return f
}

func (f *scriptedLLM) got() []llmCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llmCall(nil), f.calls...)
}

func (f *scriptedLLM) provider() Provider {
	return Provider{Ref: "fake/model-a", BaseURL: f.URL, Style: f.style, Model: "model-a", KeyValue: "fake-local-key"}
}

func systemPromptOf(style tn.ClientStyle, body map[string]any) string {
	if style == tn.StyleAnthropic {
		if s, ok := body["system"].(string); ok {
			return s
		}
		var b strings.Builder
		blocks, _ := body["system"].([]any)
		for _, x := range blocks {
			m, _ := x.(map[string]any)
			s, _ := m["text"].(string)
			b.WriteString(s)
		}
		return b.String()
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return ""
	}
	m, _ := msgs[0].(map[string]any)
	if m["role"] != "system" {
		return ""
	}
	s, _ := m["content"].(string)
	return s
}

// invalidRequest is why the real API would refuse body; "" = it would not.
func invalidRequest(style tn.ClientStyle, body map[string]any) string {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return "messages: empty"
	}
	open := map[string]bool{} // tool calls still without their result
	usedTools := false
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		var results []string
		var uses []string
		if style == tn.StyleAnthropic {
			if role != "user" && role != "assistant" {
				return fmt.Sprintf("messages.%d: role %q", i, role)
			}
			blocks, _ := m["content"].([]any)
			for _, x := range blocks {
				b, _ := x.(map[string]any)
				switch b["type"] {
				case "text":
					if s, _ := b["text"].(string); strings.TrimSpace(s) == "" {
						return fmt.Sprintf("messages.%d: text content blocks must be non-empty", i)
					}
				case "tool_use":
					uses = append(uses, fmt.Sprint(b["id"]))
				case "tool_result":
					results = append(results, fmt.Sprint(b["tool_use_id"]))
				}
			}
		} else {
			calls, _ := m["tool_calls"].([]any)
			for _, x := range calls {
				b, _ := x.(map[string]any)
				uses = append(uses, fmt.Sprint(b["id"]))
			}
			if role == "tool" {
				results = append(results, fmt.Sprint(m["tool_call_id"]))
			}
		}
		for _, id := range results {
			if !open[id] {
				return fmt.Sprintf("messages.%d: result for %s without its call", i, id)
			}
			delete(open, id)
		}
		if len(open) > 0 && (style == tn.StyleAnthropic || role != "tool") {
			return fmt.Sprintf("messages.%d: a tool call has no result right after it", i)
		}
		for _, id := range uses {
			open[id], usedTools = true, true
		}
	}
	if len(open) > 0 {
		return "a tool call has no result"
	}
	if ts, _ := body["tools"].([]any); usedTools && style == tn.StyleAnthropic && len(ts) == 0 {
		return "tools: required when the conversation has tool_use blocks"
	}
	return ""
}

func serveAnthropic(w http.ResponseWriter, stream bool, id string, rp llmReply) {
	stop := "end_turn"
	var blocks []any
	if rp.text != "" || rp.tool == "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": rp.text})
	}
	if rp.tool != "" {
		stop = "tool_use"
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": id, "name": rp.tool, "input": rp.args})
	}
	if rp.cut {
		stop = "max_tokens"
	}
	usage := map[string]any{"input_tokens": rp.in, "output_tokens": rp.out, "cache_read_input_tokens": rp.read, "cache_creation_input_tokens": rp.write}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, js(map[string]any{"id": "m", "type": "message", "role": "assistant", "content": blocks, "stop_reason": stop, "usage": usage}))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(kind string, v map[string]any) {
		v["type"] = kind
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, js(v))
	}
	// As the real API: message_start has the input counts, message_delta
	// repeats them next to the final output count.
	start := map[string]any{"input_tokens": rp.in, "output_tokens": 1, "cache_read_input_tokens": rp.read, "cache_creation_input_tokens": rp.write}
	ev("message_start", map[string]any{"message": map[string]any{"id": "m", "type": "message", "role": "assistant", "content": []any{}, "usage": start}})
	for i, x := range blocks {
		b := x.(map[string]any)
		if b["type"] == "text" {
			ev("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			ev("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": b["text"]}})
		} else {
			ev("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": id, "name": rp.tool, "input": map[string]any{}}})
			ev("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": cmp.Or(rp.raw, js(rp.args))}})
		}
		ev("content_block_stop", map[string]any{"index": i})
	}
	ev("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": usage})
	ev("message_stop", map[string]any{})
}

func serveOpenAI(w http.ResponseWriter, stream bool, id string, rp llmReply) {
	stop := "stop"
	msg := map[string]any{"role": "assistant", "content": rp.text}
	if rp.tool != "" {
		stop = "tool_calls"
		msg = map[string]any{"role": "assistant", "content": rp.text, "tool_calls": []any{map[string]any{"index": 0, "id": id, "type": "function",
			"function": map[string]any{"name": rp.tool, "arguments": js(rp.args)}}}}
	}
	if rp.cut {
		stop = "length"
	}
	prompt := rp.in + rp.read + rp.write
	usage := map[string]any{"prompt_tokens": prompt, "completion_tokens": rp.out, "total_tokens": prompt + rp.out,
		"prompt_tokens_details": map[string]any{"cached_tokens": rp.read, "cache_write_tokens": rp.write}}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, js(map[string]any{"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": stop}}, "usage": usage}))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: %s\n\n", js(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": msg}}}))
	fmt.Fprintf(w, "data: %s\n\n", js(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": stop}}}))
	fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", js(map[string]any{"choices": []any{}, "usage": usage}))
}
