// Package acp is `karya acp`: an Agent Client Protocol agent on stdio
// (JSON-RPC 2.0, one message per line) for editors such as Zed. It is a thin
// adapter onto the folder's karya server; there is no second engine. Each
// ACP session gets its own connection to the server for its cwd.
//
// Mapping: text → agent_message_chunk, tool_call → tool_call, tool_result
// → tool_call_update, todo → plan, ask → session/request_permission,
// done → the session/prompt response's stopReason. Modes: "default" asks
// before tools that change things, "bypass" never asks.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders saveImage checks pasted images with
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

// ProtocolVersion is the ACP major version spoken.
const ProtocolVersion = 1

// Main runs the agent on stdin/stdout. Logs go to stderr (editors show them).
func Main(args []string) int {
	a := New(os.Stdin, os.Stdout, client.ExecSpawn)
	if err := a.Serve(context.Background()); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(os.Stderr, "karya acp:", err)
		return 1
	}
	return 0
}

type rpcMsg struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Agent is one ACP connection (one editor).
type Agent struct {
	in    io.Reader
	out   io.Writer
	spawn client.SpawnFunc
	wmu   sync.Mutex

	mu       sync.Mutex
	sessions map[string]*session
	nextID   int64
	pending  map[string]chan rpcMsg // our outgoing requests (permission) by id
}

type session struct {
	id     string // the ACP session id; equals the karya session once known
	karya  string // karya session id ("" until the first turn names it)
	cwd    string
	mode   string
	conn   *client.Conn
	mu     sync.Mutex
	turn   chan wire.Frame // frames for the prompt in flight; nil when idle
	submit uint64
	tnum   int64
	// results answers queries by the seq of the query frame.
	results map[uint64]chan wire.Frame
}

// query asks the karya server one thing (models, model) and waits for the
// result. The session id is s.karya when known, else the ACP id, which the
// server then knows too (a model pinned before the first turn).
func (s *session) query(ctx context.Context, name, arg string) (string, error) {
	s.mu.Lock()
	id := s.karya
	if id == "" {
		id = s.id
	}
	if s.results == nil {
		s.results = map[uint64]chan wire.Frame{}
	}
	ch := make(chan wire.Frame, 1)
	seq, err := s.conn.Send(wire.Frame{Kind: wire.KindQuery, Query: name, Text: arg, Session: id})
	if err == nil {
		s.results[seq] = ch
	}
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	defer func() { s.mu.Lock(); delete(s.results, seq); s.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case f, ok := <-ch:
		if !ok {
			return "", errors.New("lost the connection to the karya server")
		}
		if f.IsError {
			return "", errors.New(f.Output)
		}
		return f.Output, nil
	}
}

// models is the ACP "models" block for session/new: every provider/model
// the server lists (cached a week server-side) and the session's current.
func (s *session) models(ctx context.Context) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := s.query(ctx, "models", "")
	if err != nil {
		return nil
	}
	cur, _ := s.query(ctx, "model", "")
	var avail []map[string]any
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "current ") || strings.HasPrefix(t, "(") || strings.HasSuffix(t, "models)") || strings.HasSuffix(t, "model)") {
			continue
		}
		t = strings.TrimSpace(strings.TrimPrefix(t, "▶"))
		f := strings.Fields(t)
		if len(f) == 0 || !strings.Contains(f[0], "/") {
			continue
		}
		avail = append(avail, map[string]any{"modelId": f[0], "name": f[0]})
	}
	if len(avail) == 0 {
		return nil
	}
	return map[string]any{"availableModels": avail, "currentModelId": strings.TrimSpace(cur)}
}

// New returns an agent reading in and writing out.
func New(in io.Reader, out io.Writer, spawn client.SpawnFunc) *Agent {
	return &Agent{in: in, out: out, spawn: spawn, sessions: map[string]*session{}, pending: map[string]chan rpcMsg{}}
}

func (a *Agent) write(m rpcMsg) {
	m.JSONRPC = "2.0"
	b, _ := json.Marshal(m)
	a.wmu.Lock()
	defer a.wmu.Unlock()
	a.out.Write(append(b, '\n'))
}

func (a *Agent) reply(id *json.RawMessage, result any, err error) {
	if id == nil {
		return // notification
	}
	if err != nil {
		code := -32603
		if errors.Is(err, errMethodNotFound) {
			code = -32601
		}
		a.write(rpcMsg{ID: id, Error: &rpcError{Code: code, Message: err.Error()}})
		return
	}
	b, _ := json.Marshal(result)
	a.write(rpcMsg{ID: id, Result: b})
}

func (a *Agent) notify(method string, params any) {
	b, _ := json.Marshal(params)
	a.write(rpcMsg{Method: method, Params: b})
}

// request sends a request to the editor and waits for its response.
func (a *Agent) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	a.mu.Lock()
	a.nextID++
	key := fmt.Sprintf("%d", a.nextID)
	ch := make(chan rpcMsg, 1)
	a.pending[key] = ch
	a.mu.Unlock()
	raw := json.RawMessage(key)
	b, _ := json.Marshal(params)
	a.write(rpcMsg{ID: &raw, Method: method, Params: b})
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		a.mu.Lock()
		delete(a.pending, key)
		a.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Serve reads messages until EOF. Requests run concurrently (a prompt
// blocks until its turn ends, while cancel and permission replies flow).
func (a *Agent) Serve(ctx context.Context) error {
	sc := bufio.NewScanner(a.in)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m rpcMsg
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			a.write(rpcMsg{ID: nil, Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if m.Method == "" && m.ID != nil { // a response to one of our requests
			a.mu.Lock()
			ch := a.pending[string(*m.ID)]
			delete(a.pending, string(*m.ID))
			a.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		wg.Add(1)
		go func(m rpcMsg) {
			defer wg.Done()
			res, err := a.handle(ctx, m)
			a.reply(m.ID, res, err)
			if err == nil {
				a.advertiseCommands(ctx, m.Method, m.Params, res) // commands.go
			}
		}(m)
	}
	return sc.Err()
}

var modes = map[string]any{
	"currentModeId": "default",
	"availableModes": []map[string]string{
		{"id": "default", "name": "Ask", "description": "Ask before tools that change files or run commands"},
		{"id": "bypass", "name": "Bypass", "description": "Never ask"},
	},
}

func (a *Agent) handle(ctx context.Context, m rpcMsg) (any, error) {
	switch m.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"agentCapabilities": map[string]any{
				"loadSession":        true,
				"promptCapabilities": map[string]bool{"image": true, "audio": false, "embeddedContext": true},
			},
			"agentInfo":   map[string]string{"name": "karya", "title": "Karya"},
			"authMethods": []any{},
		}, nil
	case "authenticate":
		return map[string]any{}, nil // keys are resolved locally by karya
	case "session/new", "session/load":
		var p struct {
			Cwd       string `json:"cwd"`
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(m.Params, &p)
		s, err := a.open(ctx, p.Cwd, p.SessionID)
		if err != nil {
			return nil, err
		}
		res := map[string]any{"modes": modes}
		if m.Method != "session/load" {
			res["sessionId"] = s.id
		}
		if ms := s.models(ctx); ms != nil {
			res["models"] = ms
		}
		return res, nil
	case "session/set_model":
		var p struct{ SessionID, ModelID string }
		json.Unmarshal(m.Params, &p)
		s := a.get(p.SessionID)
		if s == nil {
			return nil, fmt.Errorf("unknown session %q", p.SessionID)
		}
		if p.ModelID == "" {
			return nil, errors.New("modelId required")
		}
		if _, err := s.query(ctx, "model", p.ModelID); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.karya == "" {
			s.karya = s.id // the server knows this id now; the first prompt must use it
		}
		s.mu.Unlock()
		return map[string]any{}, nil
	case "session/set_mode":
		var p struct{ SessionID, ModeID string }
		json.Unmarshal(m.Params, &p)
		s := a.get(p.SessionID)
		if s == nil {
			return nil, fmt.Errorf("unknown session %q", p.SessionID)
		}
		if p.ModeID != "default" && p.ModeID != "bypass" {
			return nil, fmt.Errorf("unknown mode %q", p.ModeID)
		}
		s.mu.Lock()
		s.mode = p.ModeID
		s.mu.Unlock()
		return map[string]any{}, nil
	case "session/prompt":
		var p struct {
			SessionID string            `json:"sessionId"`
			Prompt    []json.RawMessage `json:"prompt"`
		}
		json.Unmarshal(m.Params, &p)
		s := a.get(p.SessionID)
		if s == nil {
			return nil, fmt.Errorf("unknown session %q", p.SessionID)
		}
		text, images, notes := promptText(s.cwd, p.Prompt)
		for _, n := range notes {
			a.notify("session/update", map[string]any{"sessionId": s.id, "update": update(wire.Frame{Kind: wire.KindNotice, Text: n})})
		}
		return a.prompt(ctx, s, text, images)
	case "session/cancel":
		var p struct{ SessionID string }
		json.Unmarshal(m.Params, &p)
		if s := a.get(p.SessionID); s != nil {
			s.mu.Lock()
			k, t := s.karya, s.tnum
			s.mu.Unlock()
			s.conn.Send(wire.Frame{Kind: wire.KindCancel, Session: k, Turn: t})
		}
		return nil, nil
	}
	return nil, fmt.Errorf("%w: %s", errMethodNotFound, m.Method)
}

// errMethodNotFound is answered with JSON-RPC's -32601, every other error
// with -32603.
var errMethodNotFound = errors.New("method not found")

func (a *Agent) get(id string) *session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "acp-" + hex.EncodeToString(b)
}

// open connects to (or starts) the server for cwd. load = resume a karya session id.
func (a *Agent) open(ctx context.Context, cwd, load string) (*session, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	conn, err := client.Ensure(ctx, cwd, a.spawn, max(10*time.Second, client.StartWait))
	if err != nil {
		return nil, err
	}
	s := &session{id: newID(), cwd: cwd, mode: "default", conn: conn}
	if load != "" {
		s.id, s.karya = load, load
	}
	a.mu.Lock()
	a.sessions[s.id] = s
	a.mu.Unlock()
	go a.read(s)
	// A cloned repo's MCP servers (.mcp.json, opencode.json) start only once
	// trusted: say on stderr which were skipped, or start them when
	// KARYA_TRUST_PROJECT_MCP=1 asks to (no trust is recorded).
	if trustProjectMCPEnv() {
		if _, err := s.query(ctx, "mcp", "allow"); err != nil {
			fmt.Fprintln(os.Stderr, "karya acp: KARYA_TRUST_PROJECT_MCP:", err)
		}
	} else if note, err := s.query(ctx, "mcp_untrusted", ""); err == nil && note != "" { // an older server: nothing to say
		fmt.Fprintln(os.Stderr, "karya acp:", note)
	}
	return s, nil
}

// trustProjectMCPEnv reports KARYA_TRUST_PROJECT_MCP=1.
func trustProjectMCPEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KARYA_TRUST_PROJECT_MCP"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// promptText flattens ACP content blocks into one prompt. An image block is
// saved under pasteDir and named by its path, as a pasted image is in the
// terminal; the model opens it with read. images are the image files the
// user named or attached; what an embedded file's content names is not among
// them. notes say which mentions could not be found.
func promptText(cwd string, blocks []json.RawMessage) (text string, images, notes []string) {
	var parts []string
	for _, raw := range blocks {
		var b struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			URI      string `json:"uri"`
			Name     string `json:"name"`
			MimeType string `json:"mimeType"`
			Data     string `json:"data"`
			Resource struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"resource"`
		}
		json.Unmarshal(raw, &b)
		switch b.Type {
		case "text":
			t, n := server.AttachMentions([]string{cwd}, b.Text)
			parts, notes = append(parts, t), append(notes, n...)
		case "resource":
			parts = append(parts, fmt.Sprintf("<file uri=%q>\n%s\n</file>", b.Resource.URI, b.Resource.Text))
		case "resource_link":
			parts = append(parts, "@"+strings.TrimPrefix(b.URI, "file://"))
		case "image":
			if p, err := saveImage(pasteDir(), b.MimeType, b.Data); err == nil {
				parts = append(parts, p)
			} else if strings.HasPrefix(b.URI, "file://") {
				parts = append(parts, strings.TrimPrefix(b.URI, "file://"))
			} else {
				fmt.Fprintln(os.Stderr, "karya acp: image dropped:", err)
				continue
			}
		default:
			continue
		}
		if b.Type != "resource" {
			images = append(images, server.PromptImages(parts[len(parts)-1])...)
		}
	}
	return strings.Join(parts, "\n\n"), images, notes
}

// pasteDir matches the terminal's: per-user, so another account cannot read it.
func pasteDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("karya-%d", os.Getuid()), "paste")
}

// saveImage writes a base64 ACP image to a new file under dir. Data that is
// not a decodable image is refused here, so it never reaches a provider.
func saveImage(dir, mime, data string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("not base64 image data")
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil {
		return "", fmt.Errorf("unreadable image (%s): %v", mime, err)
	}
	ext := map[string]string{"image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[mime]
	if ext == "" {
		ext = ".png"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "acp-image-*"+ext)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return "", err
	}
	return f.Name(), nil
}

func (a *Agent) prompt(ctx context.Context, s *session, text string, images []string) (any, error) {
	ch := make(chan wire.Frame, 256)
	s.mu.Lock()
	if s.turn != nil {
		s.mu.Unlock()
		return nil, errors.New("a prompt is already running in this session")
	}
	s.turn, s.tnum = ch, 0
	f := wire.Frame{Kind: wire.KindSubmit, Prompt: text, Images: images, Session: s.karya, Mode: s.mode}
	if f.Mode == "default" {
		f.Mode = ""
	}
	seq, err := s.conn.Send(f)
	s.submit = seq
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turn = nil
		s.mu.Unlock()
	}()
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case f, ok := <-ch:
			if !ok {
				return nil, errors.New("lost the connection to the karya server")
			}
			switch f.Status {
			case wire.StatusOK:
				return map[string]string{"stopReason": "end_turn"}, nil
			case wire.StatusCancelled:
				return map[string]string{"stopReason": "cancelled"}, nil
			default:
				msg := f.Error
				if msg == "" {
					msg = f.Status
				}
				return nil, errors.New(msg)
			}
		}
	}
}

// read forwards every server frame as a session/update; a done for the
// prompt in flight resolves it. Turns started by the server itself (a
// watch, a background task) stream to the editor too.
func (a *Agent) read(s *session) {
	for {
		f, err := s.conn.Recv()
		if err != nil {
			if wire.Recoverable(err) {
				continue
			}
			s.mu.Lock()
			if s.turn != nil {
				close(s.turn)
				s.turn = nil
			}
			for k, ch := range s.results {
				close(ch)
				delete(s.results, k)
			}
			s.mu.Unlock()
			return
		}
		if f.Kind == wire.KindResult {
			s.mu.Lock()
			ch := s.results[f.ReplyTo]
			s.mu.Unlock()
			if ch != nil {
				ch <- f
			}
			continue
		}
		s.mu.Lock()
		if f.Session != "" && s.karya == "" {
			s.karya = f.Session
		}
		mine := f.Kind == wire.KindDone && f.ReplyTo != 0 && f.ReplyTo == s.submit
		if f.Kind == wire.KindQueued && f.ReplyTo == s.submit {
			s.tnum = f.Turn
		} else if s.turn != nil && s.tnum == 0 && f.Turn != 0 && !mine {
			s.tnum = f.Turn
		}
		turn, tnum, id := s.turn, s.tnum, s.id
		s.mu.Unlock()

		if f.Kind == wire.KindDone {
			if turn != nil && (mine || (f.ReplyTo == 0 && f.Turn == tnum)) {
				turn <- f
			}
			continue
		}
		if f.Kind == wire.KindAsk {
			go a.ask(s, f)
			continue
		}
		if u := update(f); u != nil {
			a.notify("session/update", map[string]any{"sessionId": id, "update": u})
		}
	}
}

func toolKind(tool string) string {
	switch tool {
	case "read", "notebook_read":
		return "read"
	case "edit", "write", "apply_patch", "notebook_edit":
		return "edit"
	case "bash", "bash_output", "kill_shell":
		return "execute"
	case "grep", "glob", "tool_search":
		return "search"
	case "webfetch", "web_fetch", "web_open", "web_search", "websearch":
		return "fetch"
	case "task", "huddle":
		return "think"
	}
	return "other"
}

func title(f wire.Frame) string {
	var args map[string]any
	json.Unmarshal(f.Args, &args)
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "query", "question", "prompt"} {
		if v, ok := args[k].(string); ok && v != "" {
			if len(v) > 80 {
				v = v[:80] + "…"
			}
			return f.Tool + ": " + v
		}
	}
	return f.Tool
}

// update maps one server frame to an ACP session update (nil = nothing to show).
func update(f wire.Frame) map[string]any {
	switch f.Kind {
	case wire.KindText:
		if f.Text == "" {
			return nil
		}
		return map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": f.Text}}
	case wire.KindToolCall:
		u := map[string]any{"sessionUpdate": "tool_call", "toolCallId": f.ID, "title": title(f),
			"kind": toolKind(f.Tool), "status": "in_progress"}
		if len(f.Args) > 0 {
			u["rawInput"] = f.Args
		}
		return u
	case wire.KindToolResult:
		status := "completed"
		if f.IsError {
			status = "failed"
		}
		text := f.Output
		if f.Patch != "" {
			text = f.Patch
		}
		return map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": f.ID, "status": status,
			"content": []any{map[string]any{"type": "content", "content": map[string]string{"type": "text", "text": text}}}}
	case wire.KindTodo:
		entries := make([]map[string]string, 0, len(f.Todos))
		for _, t := range f.Todos {
			st := t.Status
			if st == "done" {
				st = "completed"
			}
			entries = append(entries, map[string]string{"content": t.Text, "priority": "medium", "status": st})
		}
		return map[string]any{"sessionUpdate": "plan", "entries": entries}
	case wire.KindNotice: // e.g. an image the model could not be given
		return map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]string{"type": "text", "text": "(" + f.Text + ")\n"}}
	case wire.KindCompacted:
		return map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]string{"type": "text",
			"text": fmt.Sprintf("(context compacted: %d → %d tokens)", f.TokensBefore, f.TokensAfter)}}
	}
	return nil
}

type permOpt struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// permOptions are the session/request_permission options for a karya ask,
// and the answer each one sends back. A question with its own options offers
// them; a permission ask offers exactly the answers it carries (a one-time
// ask never gains an allow_always); no options = allow/always/reject.
func permOptions(options []string) ([]permOpt, map[string]string) {
	all := []permOpt{{"allow_once", "Allow", "allow_once"}, {"allow_always", "Always allow", "allow_always"}, {"reject_once", "Reject", "reject_once"}}
	answers := map[string]string{"allow_once": "yes", "allow_always": "always", "reject_once": "no"}
	if len(options) == 0 {
		return all, answers
	}
	if !isPermission(options) {
		var opts []permOpt
		answers = map[string]string{}
		for i, o := range options {
			id := fmt.Sprintf("opt-%d", i)
			opts = append(opts, permOpt{id, o, "allow_once"})
			answers[id] = o
		}
		return opts, answers
	}
	var opts []permOpt
	for _, o := range all {
		if slices.Contains(options, answers[o.OptionID]) {
			opts = append(opts, o)
		}
	}
	return opts, answers
}

// ask turns a karya ask into session/request_permission (see permOptions).
func (a *Agent) ask(s *session, f wire.Frame) {
	opts, answers := permOptions(f.Options)
	s.mu.Lock()
	id := s.id
	s.mu.Unlock()
	res, err := a.request(context.Background(), "session/request_permission", map[string]any{
		"sessionId": id,
		"toolCall":  map[string]any{"toolCallId": f.ID, "title": f.Question, "status": "pending"},
		"options":   opts,
	})
	answer := "no"
	if err == nil {
		var r struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		json.Unmarshal(res, &r)
		if r.Outcome.Outcome == "selected" {
			if v, ok := answers[r.Outcome.OptionID]; ok {
				answer = v
			}
		}
	}
	s.conn.Send(wire.Frame{Kind: wire.KindAnswer, Session: f.Session, Turn: f.Turn, ID: f.ID, Answer: answer})
}

func isPermission(opts []string) bool {
	for _, o := range opts {
		if o == "yes" || o == "always" || o == "no" {
			return true
		}
	}
	return false
}
