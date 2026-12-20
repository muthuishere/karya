//go:build !windows

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

// ---- a scripted, recording model API ------------------------------------
//
// fakeAPI speaks OpenAI chat completions or Anthropic messages (streamed),
// records every request byte for byte, and answers from a script that looks
// only at the request itself (stateless, so a retried request gets the same
// answer).

// apiCall is one request the fake got.
type apiCall struct {
	Path     string
	Raw      []byte          // the body as sent
	System   json.RawMessage // Anthropic "system", or OpenAI's leading system messages
	Tools    json.RawMessage
	CacheKey string // prompt_cache_key, if any
	Messages []map[string]any
	sysText  string
}

// toolCall is one tool call the script makes.
type toolCall struct {
	name string
	args map[string]any
}

// viaCallTool calls a tool that is not in the request's tools array (every
// tool but the core ones) the way a model must: through call_tool.
func viaCallTool(name string, args map[string]any) toolCall {
	return toolCall{"call_tool", map[string]any{"name": name, "arguments": args}}
}

type reply struct {
	text  string
	calls []toolCall
}

type fakeAPI struct {
	t            *testing.T
	style        string // openai | anthropic
	script       func(apiCall) reply
	promptTokens int // reported usage per call
	// cumulative makes an anthropic stream report usage the way the live API
	// does: cache reads in message_start, and message_delta repeating the
	// cumulative input and cache fields.
	cumulative bool

	mu    sync.Mutex
	calls []apiCall
	srv   *httptest.Server
}

func newFakeAPI(t *testing.T, style string, script func(apiCall) reply) *fakeAPI {
	f := &fakeAPI{t: t, style: style, script: script, promptTokens: 4321}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// providerJSON is this fake as a karya.json provider entry.
func (f *fakeAPI) providerJSON() map[string]any {
	return map[string]any{"baseURL": f.srv.URL + "/v1", "key": "env:FAKE_KEY", "style": f.style}
}

func (f *fakeAPI) all() []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiCall(nil), f.calls...)
}

// where is every recorded request for which pred holds.
func (f *fakeAPI) where(pred func(apiCall) bool) []apiCall {
	var out []apiCall
	for _, c := range f.all() {
		if pred(c) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/models") {
		w.Write([]byte(`{"data":[{"id":"m1"}]}`))
		return
	}
	raw, _ := io.ReadAll(r.Body)
	c := parseCall(r.URL.Path, raw)
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	rep := f.script(c)
	if rep.text == "" && len(rep.calls) == 0 {
		rep.text = "ok." // never empty: an empty answer is retried by stop recovery
	}
	var mode struct {
		Stream bool `json:"stream"`
	}
	json.Unmarshal(raw, &mode)
	if !mode.Stream { // sub-agents and one-shot calls ask for one JSON body
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(f.plainBody(n, rep))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if f.style == "anthropic" {
		f.anthropicStream(w, n, rep)
	} else {
		f.openAIStream(w, n, rep)
	}
}

// plainBody is the non-streamed response for rep.
func (f *fakeAPI) plainBody(n int, rep reply) map[string]any {
	if f.style == "anthropic" {
		var content []any
		stop := "end_turn"
		if rep.text != "" {
			content = append(content, map[string]any{"type": "text", "text": rep.text})
		}
		for i, tc := range rep.calls {
			stop = "tool_use"
			content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d_%d", n, i), "name": tc.name, "input": tc.args})
		}
		return map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "m1",
			"content": content, "stop_reason": stop, "usage": map[string]any{"input_tokens": f.promptTokens, "output_tokens": 7}}
	}
	msg := map[string]any{"role": "assistant", "content": rep.text}
	finish := "stop"
	if len(rep.calls) > 0 {
		finish = "tool_calls"
		var tcs []any
		for i, tc := range rep.calls {
			args, _ := json.Marshal(tc.args)
			tcs = append(tcs, map[string]any{"id": fmt.Sprintf("call_%d_%d", n, i), "type": "function",
				"function": map[string]any{"name": tc.name, "arguments": string(args)}})
		}
		msg["tool_calls"] = tcs
	}
	return map[string]any{"id": fmt.Sprintf("chatcmpl-%d", n), "object": "chat.completion", "model": "m1",
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": f.promptTokens, "completion_tokens": 7, "total_tokens": f.promptTokens + 7}}
}

func (f *fakeAPI) openAIStream(w io.Writer, n int, rep reply) {
	chunk := func(v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", b) }
	finish := "stop"
	if rep.text != "" {
		chunk(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": rep.text}}}})
	}
	if len(rep.calls) > 0 {
		finish = "tool_calls"
		var tcs []any
		for i, tc := range rep.calls {
			args, _ := json.Marshal(tc.args)
			tcs = append(tcs, map[string]any{"index": i, "id": fmt.Sprintf("call_%d_%d", n, i), "type": "function",
				"function": map[string]any{"name": tc.name, "arguments": string(args)}})
		}
		chunk(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": tcs}}}})
	}
	chunk(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}})
	chunk(map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": f.promptTokens, "completion_tokens": 7, "total_tokens": f.promptTokens + 7}})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func (f *fakeAPI) startUsage() map[string]any {
	if f.cumulative {
		return map[string]any{"input_tokens": f.promptTokens, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 0, "output_tokens": 1}
	}
	return map[string]any{"input_tokens": f.promptTokens, "output_tokens": 1}
}

func (f *fakeAPI) anthropicStream(w io.Writer, n int, rep reply) {
	ev := func(name string, v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b) }
	ev("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message",
		"role": "assistant", "content": []any{}, "model": "m1", "usage": f.startUsage()}})
	idx := 0
	if rep.text != "" {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "text_delta", "text": rep.text}})
		ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	stop := "end_turn"
	for i, tc := range rep.calls {
		stop = "tool_use"
		args, _ := json.Marshal(tc.args)
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{
			"type": "tool_use", "id": fmt.Sprintf("toolu_%d_%d", n, i), "name": tc.name, "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(args)}})
		ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	delta := map[string]any{"output_tokens": 7}
	if f.cumulative {
		delta = map[string]any{"input_tokens": f.promptTokens, "cache_read_input_tokens": 1000, "cache_creation_input_tokens": 0, "output_tokens": 7}
	}
	ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": delta})
	ev("message_stop", map[string]any{"type": "message_stop"})
}

func parseCall(path string, raw []byte) apiCall {
	c := apiCall{Path: path, Raw: raw}
	var body struct {
		System   json.RawMessage   `json:"system"`
		Tools    json.RawMessage   `json:"tools"`
		Messages []json.RawMessage `json:"messages"`
		Key      string            `json:"prompt_cache_key"`
	}
	json.Unmarshal(raw, &body)
	c.Tools, c.CacheKey = body.Tools, body.Key
	var sys []string
	if len(body.System) > 0 {
		c.System = body.System
		var v any
		json.Unmarshal(body.System, &v)
		sys = append(sys, collectText(v)...)
	}
	leading := true
	var sysMsgs [][]byte
	for _, m := range body.Messages {
		var mm map[string]any
		json.Unmarshal(m, &mm)
		if leading && mm["role"] == "system" { // OpenAI: the system prompt is the leading system message(s)
			sysMsgs = append(sysMsgs, m)
			sys = append(sys, collectText(mm["content"])...)
			continue
		}
		leading = false
		c.Messages = append(c.Messages, mm)
	}
	if len(sysMsgs) > 0 {
		c.System = bytes.Join(sysMsgs, []byte(","))
	}
	c.sysText = strings.Join(sys, "\n")
	return c
}

// collectText is every text in a message content value.
func collectText(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		out = append(out, x)
	case []any:
		for _, e := range x {
			out = append(out, collectText(e)...)
		}
	case map[string]any:
		for _, k := range []string{"text", "content"} {
			if val, ok := x[k]; ok {
				out = append(out, collectText(val)...)
			}
		}
	}
	return out
}

func isToolResult(m map[string]any) bool {
	if m["role"] == "tool" {
		return true
	}
	if blocks, ok := m["content"].([]any); ok && m["role"] == "user" {
		for _, b := range blocks {
			if bm, _ := b.(map[string]any); bm["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

// systemText is the request's system prompt as text.
func (c apiCall) systemText() string { return c.sysText }

// lastUser is the text of the newest user message that is not a tool result.
func (c apiCall) lastUser() string {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if m := c.Messages[i]; m["role"] == "user" && !isToolResult(m) {
			return strings.Join(collectText(m["content"]), "\n")
		}
	}
	return ""
}

// afterTool: the newest message is a tool result (the model is being asked
// to go on after its tool calls).
func (c apiCall) afterTool() bool {
	return len(c.Messages) > 0 && isToolResult(c.Messages[len(c.Messages)-1])
}

// toolOutputs is every tool result's text, oldest first.
func (c apiCall) toolOutputs() []string {
	var out []string
	for _, m := range c.Messages {
		if isToolResult(m) {
			out = append(out, strings.Join(collectText(m["content"]), "\n"))
		}
	}
	return out
}

// allText is every text in the request, system prompt included.
func (c apiCall) allText() string {
	parts := []string{c.sysText}
	for _, m := range c.Messages {
		parts = append(parts, collectText(m["content"])...)
	}
	return strings.Join(parts, "\n")
}

// configJSON is a ~/.karya/karya.json with these fakes as providers, plus
// any other top-level keys (hooks, outputStyle, ...).
func configJSON(provs map[string]*fakeAPI, extra map[string]any) string {
	p := map[string]any{}
	for name, f := range provs {
		p[name] = f.providerJSON()
	}
	m := map[string]any{"provider": p}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// ---- running karya -----------------------------------------------------

// folder is a fresh project folder (symlinks resolved, as the server
// canonicalises its root).
func folder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// portMu guards KARYA_RUNTIME_DIR in this process while a portfile is read.
var portMu sync.Mutex

// stopServer ends the folder's server (if one runs) and waits until its
// process is gone. The portfile is looked up in the env's runtime dir, not
// this test process's.
func (e *env) stopServer(dir string) {
	portMu.Lock()
	old, had := os.LookupEnv("KARYA_RUNTIME_DIR")
	os.Setenv("KARYA_RUNTIME_DIR", e.runtime)
	info, _, err := portfile.Read(dir)
	if had {
		os.Setenv("KARYA_RUNTIME_DIR", old)
	} else {
		os.Unsetenv("KARYA_RUNTIME_DIR")
	}
	portMu.Unlock()
	if err != nil {
		return
	}
	syscall.Kill(info.PID, syscall.SIGTERM)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(info.PID, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	syscall.Kill(info.PID, syscall.SIGKILL)
	e.t.Logf("server %d ignored SIGTERM for 20s; killed", info.PID)
}

// karya runs `karya -p --dir dir --output-format format args...` with
// extra env on top of the env's, retrying once when the freshly built
// server was slow to come up (nothing was submitted then).
func (e *env) karya(dir, model, format string, extra []string, args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	e.t.Cleanup(func() { e.stopServer(dir) })
	for attempt := 0; ; attempt++ {
		cmd := exec.Command(e.bin, append([]string{"-p", "--dir", dir, "--output-format", format}, args...)...)
		cmd.Env = append(append(append([]string{}, e.vars...), "KARYA_MODEL="+model), extra...)
		var so, se strings.Builder
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		code = 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		if code != 0 && attempt < 2 && strings.Contains(se.String(), "server not ready") {
			e.t.Logf("retrying: %s", strings.TrimSpace(se.String()))
			continue
		}
		return so.String(), se.String(), code
	}
}

// runJSON is karya -p --output-format json, decoded.
func (e *env) runJSON(dir, model string, extra []string, args ...string) result {
	e.t.Helper()
	so, se, code := e.karya(dir, model, "json", extra, args...)
	var r result
	if err := json.Unmarshal([]byte(so), &r); err != nil {
		e.t.Fatalf("karya -p: not json: %v\nstdout: %s\nstderr: %s", err, so, se)
	}
	r.code, r.stderr = code, se
	return r
}

// runStream is karya -p --output-format stream-json: every frame.
func (e *env) runStream(dir, model string, extra []string, args ...string) ([]map[string]any, string) {
	e.t.Helper()
	so, se, _ := e.karya(dir, model, "stream-json", extra, args...)
	var frames []map[string]any
	for _, line := range strings.Split(so, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var f map[string]any
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			e.t.Fatalf("stream-json line is not json: %v: %s\nstderr: %s", err, line, se)
		}
		frames = append(frames, f)
	}
	return frames, se
}

func mustOK(t *testing.T, r result) {
	t.Helper()
	if r.Status != "ok" {
		t.Fatalf("turn status %q error %q (exit %d)\nstderr: %s", r.Status, r.Error, r.code, r.stderr)
	}
}

type toolRun struct {
	Tool    string
	IsError bool
	Output  string
}

// callsOf is the turn's tool calls (from the json result).
func callsOf(r result) []toolRun {
	var out []toolRun
	for _, c := range r.ToolCalls {
		out = append(out, toolRun{c.Tool, c.IsError, c.Output})
	}
	return out
}

// findCall is the one call whose output contains substr.
func findCall(t *testing.T, r result, substr string) toolRun {
	t.Helper()
	for _, c := range callsOf(r) {
		if strings.Contains(c.Output, substr) {
			return c
		}
	}
	t.Fatalf("no tool call output contains %q; calls: %+v\nstderr: %s", substr, callsOf(r), r.stderr)
	return toolRun{}
}
