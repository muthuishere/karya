// Package wire is the canonical NDJSON protocol shared by the server
// (core/server), the print client (core/cmd/karya-p) and the terminal (term/).
//
// One JSON object per line, UTF-8, '\n' terminated. See PROTOCOL.md.
//
// This package must stay dependency-free (stdlib only): the terminal imports
// it and must never pull in the engine.
package wire

import "encoding/json"

// Version is the protocol version carried in every frame's "v".
const Version = 1

// MaxFrame is the largest accepted frame in bytes, newline excluded.
//
// The S2 bar is a 1 MiB tool result. JSON escaping can grow a payload up to
// 6x (\u00XX for control bytes), so 8 MiB holds a worst-case escaped 1 MiB
// payload plus envelope with room to spare.
const MaxFrame = 8 << 20

// Kind names a frame type.
type Kind string

// Server -> client kinds.
const (
	KindText           Kind = "text"
	KindThought        Kind = "thought" // the model's visible reasoning (ACP thought chunks)
	KindToolCall       Kind = "tool_call"
	KindToolResult     Kind = "tool_result"
	KindAsk            Kind = "ask"
	KindTodo           Kind = "todo"
	KindUsage          Kind = "usage"
	KindDone           Kind = "done"
	KindCompacted      Kind = "compacted"
	KindNotice         Kind = "notice"          // a one-line status for the transcript: retrying, model fallback
	KindAttached       Kind = "attached"        // reply to attach: session, active turn, latest seq
	KindQueued         Kind = "queued"          // submit accepted behind the active turn: its turn number and position
	KindResult         Kind = "result"          // answers a query, to that client only: reply_to, output, is_error
	KindThreadCreated  Kind = "thread_created"  // a child thread was spawned (ThreadID, Status, Text)
	KindThreadStatus   Kind = "thread_status"   // a child thread changed status (ThreadID, Status, Text)
	KindThreadArchived Kind = "thread_archived" // a child thread was archived (ThreadID, Status)
	KindState          Kind = "state"           // the session changed state (State): working, input_needed or idle
)

// Session states (state.State, attached.State).
const (
	StateIdle        = "idle"         // no turn is running: it is the user's move
	StateWorking     = "working"      // a turn is running
	StateInputNeeded = "input_needed" // a turn is waiting for the user's answer to an ask
)

// Client -> server kinds.
const (
	KindSubmit Kind = "submit"
	KindAnswer Kind = "answer"
	KindCancel Kind = "cancel"
	KindAttach Kind = "attach" // watch a session; replays buffered events after `since`
	KindQuery  Kind = "query"  // ask the server for state (tools, watches, ...); never starts a turn
)

// FromServer reports whether k is sent by the server.
func (k Kind) FromServer() bool {
	switch k {
	case KindText, KindThought, KindToolCall, KindToolResult, KindAsk, KindTodo, KindUsage, KindDone, KindCompacted, KindNotice, KindAttached, KindQueued, KindResult, KindThreadCreated, KindThreadStatus, KindThreadArchived, KindState:
		return true
	}
	return false
}

// FromClient reports whether k is sent by a client.
func (k Kind) FromClient() bool {
	switch k {
	case KindSubmit, KindAnswer, KindCancel, KindAttach, KindQuery:
		return true
	}
	return false
}

// Done statuses.
const (
	StatusOK        = "ok"
	StatusError     = "error"
	StatusCancelled = "cancelled"
	StatusRejected  = "rejected" // submit refused; carries reply_to = the submit's seq
)

// Rejection reasons carried in done{status:rejected}.error.
const ReasonBusy = "busy" // submit while the session's queue is full

// Frame is the single envelope for every message. Header fields are always
// meaningful; the rest are populated per kind (see PROTOCOL.md) and omitted
// when empty.
type Frame struct {
	// Header.
	V       int    `json:"v"`
	Kind    Kind   `json:"kind"`
	Session string `json:"session,omitempty"`
	// ThreadID identifies a persistent child thread within Session when set.
	// Omitted on coordinator frames; single-thread clients ignore it.
	ThreadID string `json:"thread_id,omitempty"`
	Turn     int64  `json:"turn,omitempty"`
	// Seq is monotonic per sender per session: the server numbers its events
	// per session (survives reconnect); a client numbers its own frames per
	// connection. 0 means unset.
	Seq uint64 `json:"seq,omitempty"`

	// Client auth: the nonce from the port file. Secret; never log.
	Token string `json:"token,omitempty"`

	// submit
	Prompt   string   `json:"prompt,omitempty"`
	Typed    bool     `json:"typed,omitempty"`    // a person typed Prompt: the images it names are attached; from anyone else they stay paths
	Images   []string `json:"images,omitempty"`   // files a person named in a Prompt that is not all typed (an editor's, with embedded files)
	Continue bool     `json:"continue,omitempty"` // continue newest transcript; Session set = resume that id; neither = new session
	Mode     string   `json:"mode,omitempty"`     // permission mode for this turn: "" or "default" asks before non-read-only tools; "bypass" never asks

	// attach: replay server events with seq > Since. attached: Truncated means
	// some of those events were no longer buffered.
	Since     uint64 `json:"since,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// attach: also send the saved conversation. attached: Past is it, for
	// display only (what the replayed events do not already hold).
	History bool   `json:"history,omitempty"`
	Past    []Line `json:"past,omitempty"`

	// state / attached: what the session is doing (StateIdle, ...).
	State string `json:"state,omitempty"`

	// query: the query name (tools, watches, agents, sessions, context,
	// model); its argument, if any, goes in Text.
	Query string `json:"query,omitempty"`

	// queued: 1 = next to run.
	Position int `json:"position,omitempty"`

	// text
	Text string `json:"text,omitempty"`

	// tool_call / tool_result / ask / answer: the stable call or ask id.
	ID      string          `json:"id,omitempty"`
	Tool    string          `json:"tool,omitempty"`
	Args    json.RawMessage `json:"args,omitempty"`
	Output  string          `json:"output,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
	Patch   string          `json:"patch,omitempty"` // unified diff, edit/apply_patch only
	// Parent is set on a sub-agent's tool_call/tool_result: the id of the
	// task call it runs under.
	Parent string `json:"parent,omitempty"`

	// ask / answer
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`
	Answer   string   `json:"answer,omitempty"`

	// todo: the full list each time (replace, not patch).
	Todos []Todo `json:"todos,omitempty"`

	// usage
	Usage *Usage `json:"usage,omitempty"`

	// done
	Status string `json:"status,omitempty"`

	// done (status error/rejected)
	Error string `json:"error,omitempty"`
	// done (status rejected): the client seq of the submit it answers. A
	// rejected done belongs to that request, never to another active turn.
	ReplyTo uint64 `json:"reply_to,omitempty"`

	// compacted
	Summary      string `json:"summary,omitempty"`
	TokensBefore int64  `json:"tokens_before,omitempty"`
	TokensAfter  int64  `json:"tokens_after,omitempty"`
}

// Line is one line of a saved conversation.
type Line struct {
	Role string `json:"role"` // user | assistant | tool | note
	Text string `json:"text"`
}

// Todo is one item of the todo strip.
type Todo struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending | in_progress | done
}

// Usage is provider-reported token usage. Missing numbers are omitted, never
// estimated.
type Usage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	CacheRead    int64 `json:"cache_read,omitempty"`
	CacheWrite   int64 `json:"cache_write,omitempty"`
	// ContextTokens is the prompt size of the newest model call alone (the
	// counts above may sum a turn's calls): OpenAI prompt_tokens, Anthropic
	// input + cache read + cache write. Omitted when not reported.
	ContextTokens int64 `json:"context_tokens,omitempty"`
	// ContextWindow is the model's window, omitted when Karya does not know
	// it (never a default).
	ContextWindow int64  `json:"context_window,omitempty"`
	Model         string `json:"model,omitempty"`
	// Parts is the estimated split of the newest call's context (system
	// prompt, each rules file, tools, each MCP server, messages), so a
	// context larger than expected says where it comes from.
	Parts []UsagePart `json:"parts,omitempty"`
}

// UsagePart is one named share of the context, estimated (characters / 4).
type UsagePart struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
}

// SeqTracker checks that server events arrive with strictly increasing seq
// per session. A reconnecting client keeps its tracker so replays and
// out-of-order frames are detected.
type SeqTracker struct{ last map[string]uint64 }

// Forget drops what was seen of session, so its events are accepted again.
func (t *SeqTracker) Forget(session string) { delete(t.last, session) }

// Accept reports whether f is new (seq greater than the last seen for its
// session). Frames without seq or session are always accepted.
func (t *SeqTracker) Accept(f Frame) bool {
	if f.Seq == 0 || f.Session == "" {
		return true
	}
	if t.last == nil {
		t.last = map[string]uint64{}
	}
	if f.Seq <= t.last[f.Session] {
		return false
	}
	t.last[f.Session] = f.Seq
	return true
}
