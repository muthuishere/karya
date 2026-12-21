package server

// Phase 2 — Transport-neutral thread orchestration API.
//
// One set of handlers serves:
//   - Coordinator tools (thread_spawn, thread_send, thread_list, thread_read, thread_interrupt, thread_archive)
//   - Wire query ("thread_op") used by `karya thread ...` CLI and `karya mcp`
//   - karyad HTTP endpoints (threads_http.go)
//
// No duplicated orchestration logic across transports.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/wire"
)

func init() {
	queries["thread_op"] = queryThreadOp
}

// ThreadOpRequest is the JSON envelope for the transport-neutral "thread_op" query.
type ThreadOpRequest struct {
	Op   string         `json:"op"` // spawn | send | list | read | interrupt | archive
	Args map[string]any `json:"args,omitempty"`
	Mode string         `json:"mode,omitempty"`
	// Typed: a person wrote the prompt (terminal, `karya thread`), so images
	// it names are attached. Not set for `karya mcp` and HTTP callers.
	Typed bool `json:"typed,omitempty"`
}

// ThreadOpResponse is the JSON response returned by ExecThreadOp.
type ThreadOpResponse struct {
	OK      bool         `json:"ok"`
	Output  string       `json:"output,omitempty"`
	Error   string       `json:"error,omitempty"`
	Thread  *ThreadMeta  `json:"thread,omitempty"`
	Threads []ThreadMeta `json:"threads,omitempty"`
	Entries []any        `json:"entries,omitempty"`
}

// ThreadToolSpecs returns the canonical tool definitions (name, description,
// input schema) for the 6 thread orchestration tools. Both the coordinator
// toolkit and `karya mcp` consume these definitions so schemas stay byte-identical.
func ThreadToolSpecs(agentNames []string) []tn.Tool {
	if len(agentNames) == 0 {
		agentNames = []string{"general", "explore"}
	}
	dummy := &Toolnexus{}
	return []tn.Tool{
		dummy.threadSpawnTool(agentNames),
		dummy.threadSendTool(),
		dummy.threadListTool(),
		dummy.threadReadTool(),
		dummy.threadInterruptTool(),
		dummy.threadArchiveTool(),
	}
}

func (e *Toolnexus) emitThreadLifecycle(session, threadID string, kind wire.Kind, status, text string) {
	tm := e.threadMgr()
	tm.mu.Lock()
	fn := tm.emitEvent
	tm.mu.Unlock()
	if fn != nil {
		fn(session, threadID, string(kind), status, text)
	}
}

// BindThreadEvents wires thread lifecycle frames onto srv's event stream.
func (e *Toolnexus) BindThreadEvents(srv *Server) {
	if e == nil || srv == nil {
		return
	}
	tm := e.threadMgr()
	tm.mu.Lock()
	tm.emitEvent = func(session, threadID, kind, status, text string) {
		srv.EmitThreadLifecycle(session, threadID, wire.Kind(kind), status, text)
	}
	tm.mu.Unlock()
}

// ExecThreadOp runs one of the 6 thread verbs through the exact same tool
// handlers as the coordinator, returning both structured metadata and text.
func (e *Toolnexus) ExecThreadOp(ctx context.Context, srv *Server, session string, req ThreadOpRequest) ThreadOpResponse {
	if session == "" {
		session = "default"
	}
	args := req.Args
	if args == nil {
		args = map[string]any{}
	}
	op := strings.ToLower(strings.TrimSpace(req.Op))
	if op == "stop" {
		op = "interrupt"
	}

	p, _ := e.ProviderFor(session)
	ti := &turnInfo{
		session: session,
		p:       p,
		typed:   req.Typed,
		h: TurnHooks{
			Mode: req.Mode,
			Host: &Host{S: srv, Session: session, Mode: req.Mode},
			OnNotice: func(text string) {
				if srv != nil && validID(session) {
					srv.emit(srv.sessionFor(session), wire.Frame{Kind: wire.KindNotice, Text: text})
				}
			},
		},
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx := context.WithValue(ctx, turnKey{}, ti)
	tc := &tn.ToolContext{Ctx: tctx, CallID: "op-" + op}

	_, agentNames, _ := e.resolveSubagentType("general")

	var tool tn.Tool
	switch op {
	case "spawn", "thread_spawn":
		tool = e.threadSpawnTool(agentNames)
	case "send", "thread_send":
		tool = e.threadSendTool()
	case "list", "thread_list":
		includeArchived := boolArgDefault(args, "include_archived", true)
		list := e.listThreadMetas(session, includeArchived)
		tool = e.threadListTool()
		res, err := tool.Execute(args, tc)
		if err != nil {
			return ThreadOpResponse{OK: false, Error: err.Error()}
		}
		return ThreadOpResponse{OK: !res.IsError, Output: res.Output, Threads: list}
	case "read", "thread_read":
		ref, _ := args["thread"].(string)
		te, ferr := e.findThread(session, ref)
		tool = e.threadReadTool()
		res, err := tool.Execute(args, tc)
		if err != nil {
			return ThreadOpResponse{OK: false, Error: err.Error()}
		}
		if res.IsError {
			return ThreadOpResponse{OK: false, Error: res.Output}
		}
		var metaCopy *ThreadMeta
		var entries []any
		if ferr == nil && te != nil {
			te.mu.Lock()
			m := te.meta
			te.mu.Unlock()
			metaCopy = &m
			if e.store != nil {
				entries, _ = e.store.Get(threadStoreKey(session, m.ID))
			}
		}
		return ThreadOpResponse{OK: true, Output: res.Output, Thread: metaCopy, Entries: entries}
	case "interrupt", "thread_interrupt":
		tool = e.threadInterruptTool()
	case "archive", "thread_archive":
		tool = e.threadArchiveTool()
	default:
		return ThreadOpResponse{OK: false, Error: fmt.Sprintf("unknown thread op %q (want: spawn, send, list, read, interrupt, archive)", req.Op)}
	}

	res, err := tool.Execute(args, tc)
	if err != nil {
		return ThreadOpResponse{OK: false, Error: err.Error()}
	}
	if res.IsError {
		return ThreadOpResponse{OK: false, Error: res.Output}
	}

	var meta *ThreadMeta
	switch op {
	case "spawn", "thread_spawn":
		// Return the newest thread's metadata and emit thread_created.
		if metas := e.listThreadMetas(session, true); len(metas) > 0 {
			m := metas[len(metas)-1]
			meta = &m
			e.emitThreadLifecycle(session, m.ID, wire.KindThreadCreated, string(m.Status), m.Name)
		}
	case "send", "thread_send", "interrupt", "thread_interrupt", "archive", "thread_archive":
		ref, _ := args["thread"].(string)
		if te, ferr := e.findThread(session, ref); ferr == nil && te != nil {
			te.mu.Lock()
			m := te.meta
			te.mu.Unlock()
			meta = &m
			kind := wire.KindThreadStatus
			if op == "archive" || op == "thread_archive" {
				kind = wire.KindThreadArchived
			}
			e.emitThreadLifecycle(session, m.ID, kind, string(m.Status), m.Name)
		}
	}
	return ThreadOpResponse{OK: true, Output: res.Output, Thread: meta}
}

func (e *Toolnexus) listThreadMetas(session string, includeArchived bool) []ThreadMeta {
	st := e.sessionThreadsFor(session)
	tm := e.threadMgr()
	tm.mu.Lock()
	entries := make([]*threadEntry, 0, len(st.order))
	for _, id := range st.order {
		if te := st.byID[id]; te != nil {
			entries = append(entries, te)
		}
	}
	tm.mu.Unlock()
	out := make([]ThreadMeta, 0, len(entries))
	for _, te := range entries {
		te.mu.Lock()
		m := te.meta
		te.mu.Unlock()
		if !includeArchived && m.Status == ThreadStatusArchived {
			continue
		}
		out = append(out, m)
	}
	return out
}

// queryThreadOp handles wire Query{Name: "thread_op", Text: "<json ThreadOpRequest>"}.
func queryThreadOp(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	var req ThreadOpRequest
	if err := json.Unmarshal([]byte(arg), &req); err != nil {
		return "", fmt.Errorf("invalid thread_op json: %w", err)
	}
	e.BindThreadEvents(s)
	resp := e.ExecThreadOp(ctx, s, session, req)
	b, _ := json.Marshal(resp)
	if !resp.OK {
		return string(b), errors.New(resp.Error)
	}
	return string(b), nil
}
