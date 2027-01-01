// Package wire is a LOCAL MIRROR of the server<->terminal NDJSON contract.
//
// The client agent owns the real package (core/wire). This mirror exists so
// the terminal can be built against a fake stream before the server exists.
// Swapping it out should be a mechanical import change: the UI only depends
// on the In/Out interfaces and the concrete kinds below.
package wire

// Kind is the "kind" field of an NDJSON envelope.
type Kind string

const (
	KindText           Kind = "text"
	KindToolCall       Kind = "tool_call"
	KindToolResult     Kind = "tool_result"
	KindAsk            Kind = "ask"
	KindTodo           Kind = "todo"
	KindUsage          Kind = "usage"
	KindThought        Kind = "thought"
	KindThreadCreated  Kind = "thread_created"
	KindThreadStatus   Kind = "thread_status"
	KindThreadArchived Kind = "thread_archived"
	KindDone           Kind = "done"
	KindCompacted      Kind = "compacted"
	KindNotice         Kind = "notice"
	KindQueued         Kind = "queued"
	KindResult         Kind = "result"

	KindSubmit Kind = "submit"
	KindAnswer Kind = "answer"
	KindCancel Kind = "cancel"
	KindQuery  Kind = "query"
	// Local to the link, never a frame: start a fresh session / switch to one.
	KindNewSession Kind = "new_session"
	KindResume     Kind = "resume"
)

// Header carries envelope identity (protocol version, session/turn, seq).
type Header struct {
	V       int    `json:"v"`
	Session string `json:"session,omitempty"`
	Turn    string `json:"turn,omitempty"`
	Seq     uint64 `json:"seq,omitempty"`
	// Replay marks an event that happened before this terminal attached to
	// the session (/resume): shown, but not counted as new activity.
	Replay bool `json:"-"`
}

// Hdr exposes the envelope of any message that embeds Header.
func (h Header) Hdr() Header { return h }

// In is a server -> terminal message.
type In interface{ InKind() Kind }

// Out is a terminal -> server message.
type Out interface{ OutKind() Kind }

type Text struct {
	Header
	Delta string `json:"delta"`
}

type ToolCall struct {
	Header
	ID   string `json:"id"`
	Name string `json:"name"`
	// Summary is a one-line rendering of the arguments (command, path, ...).
	Summary string `json:"summary,omitempty"`
	// Patch is a unified diff; only set for edit / apply_patch.
	Patch string `json:"patch,omitempty"`
	// Parent is the task call this call runs under (a sub-agent's tool).
	Parent string `json:"parent,omitempty"`
	// Args are the decoded arguments (used for task rows: agent, prompt).
	Args map[string]any `json:"args,omitempty"`
}

type ToolResult struct {
	Header
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Output  string `json:"output,omitempty"`
	Elapsed int64  `json:"elapsed_ms,omitempty"`
	// Patch is the unified diff the engine reports for an edit, when the call had none.
	Patch  string `json:"patch,omitempty"`
	Parent string `json:"parent,omitempty"`
	// Name is the tool's name as the result reports it; ACP agents send a
	// fuller title here ("Write /path/x.py") than at the call ("Write").
	Name string `json:"name,omitempty"`
}

type Ask struct {
	Header
	ID      string   `json:"id"`
	Prompt  string   `json:"prompt"`
	Options []string `json:"options,omitempty"` // e.g. ["yes","no"]; empty = free text
}

type TodoItem struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending | active | done
}

type Todo struct {
	Header
	Items []TodoItem `json:"items"`
}

type Usage struct {
	Header
	Model      string `json:"model,omitempty"`
	Input      int    `json:"input"`
	Output     int    `json:"output"`
	CacheRead  int    `json:"cache_read,omitempty"`
	CacheWrite int    `json:"cache_write,omitempty"`
	// Context is the tokens the newest call sent, Window the model's limit;
	// each 0 = unknown (never a guess).
	Context int `json:"context,omitempty"`
	Window  int `json:"window,omitempty"`
	// Parts is the server's estimated split of Context (system prompt,
	// rules files, tools, each MCP server, messages).
	Parts []UsagePart `json:"parts,omitempty"`
}

// UsagePart is one named share of the context, in estimated tokens.
type UsagePart struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
}

type Done struct {
	Header
	Reason string `json:"reason,omitempty"`
}

type Compacted struct {
	Header
	Summary string `json:"summary,omitempty"`
}

// Notice is a one-line status from the server: a retry, a model fallback.
type Notice struct {
	Header
	Text  string `json:"text"`
	AskID string `json:"ask_id,omitempty"` // the question this closes: it expired
}

func (Notice) InKind() Kind { return KindNotice }

// Queued: a submit is waiting behind the running turn.
type Queued struct {
	// Mine: this client's own submit (it already drew the prompt).
	Mine bool `json:"mine,omitempty"`
	Header
	Position int
	Prompt   string
}

// History is the saved conversation of the session just attached: shown, never
// run again. Note says which session it is ("" when the UI already said).
type History struct {
	Header
	Note  string
	Lines []PastLine
}

// PastLine is one saved line: user, assistant, tool or note.
type PastLine struct{ Role, Text string }

func (History) InKind() Kind { return "history" }

// Result answers a Query, to this terminal only.
type Result struct {
	Header
	Query  string
	Output string
	Error  bool
}

// Query asks the server for state (tools, watches, agents, sessions, context, model).
type Query struct {
	Name string
	Arg  string
}

// NewSession detaches from the current session; the next submit starts a new one.
type NewSession struct{}

// Resume switches the terminal to an existing session.
type Resume struct{ ID string }

type Submit struct {
	Header
	Text   string `json:"text"`
	Bypass bool   `json:"bypass,omitempty"` // run this turn without permission asks
	Mode   string `json:"mode,omitempty"`   // "default", "plan", or "bypass"
}

type Answer struct {
	Header
	AskID string `json:"ask_id"`
	Text  string `json:"text"`
}

type Cancel struct{ Header }

func (Text) InKind() Kind       { return KindText }
func (ToolCall) InKind() Kind   { return KindToolCall }
func (ToolResult) InKind() Kind { return KindToolResult }
func (Ask) InKind() Kind        { return KindAsk }
func (Todo) InKind() Kind       { return KindTodo }
func (Usage) InKind() Kind      { return KindUsage }

// ChildText is one step of a sub-agent's reply; ChildUsage one of its model
// calls' tokens. Parent is the task call the sub-agent runs under.
type ChildText struct {
	Header
	Parent, Text string
}

type ChildUsage struct {
	Header
	Parent              string
	Input, Output, Read int
}

func (ChildText) InKind() Kind  { return KindText }
func (ChildUsage) InKind() Kind { return KindUsage }

// Thought is a delta of the model's visible reasoning.
type Thought struct {
	Header
	Delta string `json:"delta"`
}

// ThreadEvent carries a child thread lifecycle transition.
type ThreadEvent struct {
	Header
	Kind     Kind   `json:"kind"`
	ThreadID string `json:"thread_id"`
	Status   string `json:"status,omitempty"`
	Text     string `json:"text,omitempty"`
}

func (ThreadEvent) InKind() Kind { return KindThreadStatus }
func (Thought) InKind() Kind     { return KindThought }
func (Done) InKind() Kind        { return KindDone }
func (Compacted) InKind() Kind   { return KindCompacted }
func (Queued) InKind() Kind      { return KindQueued }

func (Result) InKind() Kind { return KindResult }

func (Query) OutKind() Kind      { return KindQuery }
func (NewSession) OutKind() Kind { return KindNewSession }
func (Resume) OutKind() Kind     { return KindResume }
func (Submit) OutKind() Kind     { return KindSubmit }
func (Answer) OutKind() Kind     { return KindAnswer }
func (Cancel) OutKind() Kind     { return KindCancel }
