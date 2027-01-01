package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/proctree"
	"github.com/muthuishere/karya/core/shell"
	"github.com/muthuishere/karya/core/sysprompt"
	"github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/core/worktree"
)

func init() {
	queries["threads"] = queryThreads
}

// ThreadStatus describes the lifecycle state of a persistent child thread.
type ThreadStatus string

const (
	ThreadStatusRunning         ThreadStatus = "running"
	ThreadStatusIdle            ThreadStatus = "idle"
	ThreadStatusWaitingApproval ThreadStatus = "waiting_approval"
	ThreadStatusInputNeeded     ThreadStatus = "input_needed" // waits for the answer to its message_parent question
	ThreadStatusArchived        ThreadStatus = "archived"
	ThreadStatusError           ThreadStatus = "error"
	ThreadStatusIncomplete      ThreadStatus = "incomplete"

	ThreadStyleFresh = "fresh"
	ThreadStyleFork  = "fork"

	ThreadIsolationShared   = "shared"
	ThreadIsolationWorktree = "worktree"

	defaultMaxLiveThreads = 20
	defaultMaxSpawnDepth  = 3
	defaultAutoBgDelay    = 30 * time.Second
)

// busy reports whether a turn is running, waiting or not.
func (s ThreadStatus) busy() bool {
	return s == ThreadStatusRunning || s == ThreadStatusWaitingApproval || s == ThreadStatusInputNeeded
}

// ThreadLimits caps live concurrency and spawn nesting depth per session.
type ThreadLimits struct {
	MaxLiveThreads int
	MaxSpawnDepth  int
}

// ThreadBudget caps one thread turn's resource usage. Zero values mean unlimited.
type ThreadBudget struct {
	MaxTurns       int `json:"max_turns,omitempty"`
	MaxToolCalls   int `json:"max_tool_calls,omitempty"`
	MaxTokens      int `json:"max_tokens,omitempty"`
	MaxWallSeconds int `json:"max_wall_seconds,omitempty"`
}

// ThreadMeta is the persisted manifest entry for one child thread.
type ThreadMeta struct {
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	Session       string       `json:"session"`
	Agent         string       `json:"agent"`
	Style         string       `json:"style,omitempty"`
	Depth         int          `json:"depth,omitempty"`
	Model         string       `json:"model"`
	Harness       string       `json:"harness"`
	Mode          string       `json:"mode,omitempty"`
	Status        ThreadStatus `json:"status"`
	Isolation     string       `json:"isolation,omitempty"`
	Worktree      string       `json:"worktree,omitempty"`
	Branch        string       `json:"branch,omitempty"`
	WorktreeRepo  string       `json:"worktree_repo,omitempty"`
	WorktreeBase  string       `json:"worktree_base,omitempty"`
	WorktreeHook  bool         `json:"worktree_hook,omitempty"`
	Budget        ThreadBudget `json:"budget,omitempty"`
	LimitHit      string       `json:"limit_hit,omitempty"`
	Verify        string       `json:"verify,omitempty"`
	VerifyStatus  string       `json:"verify_status,omitempty"` // pass | fail
	VerifyOutput  string       `json:"verify_output,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	UpdatedAt     time.Time    `json:"updated_at"`
	Turns         int          `json:"turns"`
	ObserverCount int          `json:"observer_count,omitempty"`
	LastReply     string       `json:"last_reply,omitempty"`
	LastError     string       `json:"last_error,omitempty"`
	Question      string       `json:"question,omitempty"` // what it asks while input_needed
}

type threadManifest struct {
	Version int          `json:"version"`
	Threads []ThreadMeta `json:"threads"`
}

// threadStoreKey is the ConversationStore key for a child thread's transcript.
func threadStoreKey(session, threadID string) string {
	if session == "" {
		session = "default"
	}
	return session + "::thread::" + threadID
}

func newThreadID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "thr-" + hex.EncodeToString(b)
}

type threadManager struct {
	mu          sync.Mutex
	sessions    map[string]*sessionThreads
	childTools  []tn.Tool
	limits      ThreadLimits
	autoBgDelay time.Duration
	notify      func(session, msg, mode string) // test hook; nil uses host.S.Inject
	emitEvent   func(session, threadID string, kind string, status, text string)
}

func (e *Toolnexus) threadLimits() ThreadLimits {
	tm := e.threadMgr()
	tm.mu.Lock()
	lim := tm.limits
	tm.mu.Unlock()
	if lim.MaxLiveThreads <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KARYA_MAX_LIVE_THREADS"))); err == nil && n > 0 {
			lim.MaxLiveThreads = n
		} else {
			lim.MaxLiveThreads = defaultMaxLiveThreads
		}
	}
	if lim.MaxSpawnDepth <= 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KARYA_MAX_THREAD_DEPTH"))); err == nil && n > 0 {
			lim.MaxSpawnDepth = n
		} else {
			lim.MaxSpawnDepth = defaultMaxSpawnDepth
		}
	}
	return lim
}

func (e *Toolnexus) threadAutoBgDelay() time.Duration {
	tm := e.threadMgr()
	tm.mu.Lock()
	d := tm.autoBgDelay
	tm.mu.Unlock()
	if d > 0 {
		return d
	}
	if raw := strings.TrimSpace(os.Getenv("KARYA_THREAD_AUTOBG")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil {
			return parsed
		}
	}
	return defaultAutoBgDelay
}

func (e *Toolnexus) liveThreadCount(session string) int {
	st := e.sessionThreadsFor(session)
	tm := e.threadMgr()
	tm.mu.Lock()
	defer tm.mu.Unlock()
	n := 0
	for _, id := range st.order {
		if te := st.byID[id]; te != nil {
			te.mu.Lock()
			stVal := te.meta.Status
			te.mu.Unlock()
			if stVal.busy() {
				n++
			}
		}
	}
	return n
}

// copyForkHistory seeds a fork thread's store key with a clean copy of the
// coordinator's conversation so the fork shares the prompt prefix/cache without
// leaving any unmatched trailing tool_call from the current thread_spawn turn.
func (e *Toolnexus) copyForkHistory(session, dstKey string, ti *turnInfo) {
	if e.store == nil {
		return
	}
	var src []any
	if ti != nil {
		if live := ti.live.Load(); live != nil && len(*live) > 0 {
			src = append([]any(nil), (*live)...)
		}
	}
	if len(src) == 0 {
		if saved, err := e.store.Get(session); err == nil && len(saved) > 0 {
			src = append([]any(nil), saved...)
		}
	}
	src, _ = e.stampImages(session, src) // the live copy is from before this turn's request was built
	// Trim any trailing assistant message carrying an in-flight tool_call
	// (such as this thread_spawn call) so the forked transcript is API-valid.
	for len(src) > 0 {
		last, ok := src[len(src)-1].(map[string]any)
		if !ok || last["role"] != "assistant" {
			break
		}
		if _, hasTC := last["tool_calls"]; hasTC {
			src = src[:len(src)-1]
			continue
		}
		if blocks, ok := last["content"].([]any); ok {
			hasTU := false
			for _, b := range blocks {
				if bm, ok := b.(map[string]any); ok && bm["type"] == "tool_use" {
					hasTU = true
					break
				}
			}
			if hasTU {
				src = src[:len(src)-1]
				continue
			}
		}
		break
	}
	if len(src) > 0 {
		_ = e.store.Save(dstKey, src)
	}
}

type sessionThreads struct {
	loaded bool
	order  []string
	byID   map[string]*threadEntry
}

type threadEntry struct {
	emitMu   sync.Mutex // orders its status events; taken before mu
	mu       sync.Mutex
	meta     ThreadMeta
	cancel   context.CancelFunc
	done     chan struct{}
	client   *tn.Client
	acp      *tn.ACPClient
	acpRec   *acpTurn // what the running turn of an ACP agent did so far
	harness  tn.Harness
	toolkit  *tn.Toolkit
	provider Provider
	curHooks *tn.Hooks
	ask      func(tn.Request) (tn.Answer, error)
	mode     string
	claimed  bool        // a turn is being set up; it is not running yet
	fg       bool        // the caller waits for the running turn
	fgAsk    chan string // takes a question to that caller, which then stops waiting (mailbox.go)
}

func (te *threadEntry) id() string {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.meta.ID
}

func (e *Toolnexus) threadMgr() *threadManager {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.threads == nil {
		e.threads = &threadManager{sessions: map[string]*sessionThreads{}}
	}
	return e.threads
}

func (e *Toolnexus) threadManifestPath(session string) string {
	if e.root == "" || !validID(session) {
		return ""
	}
	return filepath.Join(e.root, ".karya", "sessions", session, "threads", "manifest.json")
}

func (e *Toolnexus) sessionThreadsFor(session string) *sessionThreads {
	if session == "" {
		session = "default"
	}
	tm := e.threadMgr()
	tm.mu.Lock()
	defer tm.mu.Unlock()
	st := tm.sessions[session]
	if st == nil {
		st = &sessionThreads{byID: map[string]*threadEntry{}}
		tm.sessions[session] = st
	}
	if !st.loaded {
		st.loaded = true
		if p := e.threadManifestPath(session); p != "" {
			if raw, err := osfile.ReadFile(p); err == nil {
				var mf threadManifest
				if json.Unmarshal(raw, &mf) == nil {
					for _, meta := range mf.Threads {
						if meta.ID == "" {
							continue
						}
						if meta.Session == "" {
							meta.Session = session
						}
						if meta.Status.busy() {
							meta.Status = ThreadStatusIdle
						}
						meta.Question = ""
						if meta.Name = cleanName(meta.Name); meta.Name == "" {
							meta.Name = meta.ID
						}
						if st.byID[meta.ID] == nil {
							st.order = append(st.order, meta.ID)
							st.byID[meta.ID] = &threadEntry{meta: meta}
						}
					}
				}
			}
		}
	}
	return st
}

func (e *Toolnexus) saveThreadManifest(session string) {
	if session == "" {
		session = "default"
	}
	p := e.threadManifestPath(session)
	if p == "" {
		return
	}
	metas := e.Threads(session)
	mf := threadManifest{Version: 1, Threads: metas}
	b, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = osfile.Rename(tmp, p)
}

// Threads returns a snapshot of all threads for session in creation order.
func (e *Toolnexus) Threads(session string) []ThreadMeta {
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
		out = append(out, te.meta)
		te.mu.Unlock()
	}
	return out
}

func (e *Toolnexus) findThread(session, ref string) (*threadEntry, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("thread reference is required")
	}
	st := e.sessionThreadsFor(session)
	tm := e.threadMgr()
	tm.mu.Lock()
	defer tm.mu.Unlock()

	if te := st.byID[ref]; te != nil {
		return te, nil
	}
	called := cleanName(ref) // as it is kept
	var archivedMatch *threadEntry
	for _, id := range st.order {
		te := st.byID[id]
		if te == nil {
			continue
		}
		te.mu.Lock()
		name, status := te.meta.Name, te.meta.Status
		te.mu.Unlock()
		if name == called {
			if status != ThreadStatusArchived {
				return te, nil
			}
			archivedMatch = te
		}
	}
	if archivedMatch != nil {
		return archivedMatch, nil
	}
	return nil, fmt.Errorf("unknown thread %q in session %q", ref, session)
}

// sessionOfAgent is the one session of this folder that has a thread or a
// running task sub-agent with the id ref, "" when none or several do.
func (e *Toolnexus) sessionOfAgent(ref string) string {
	in := map[string]bool{}
	paths, _ := filepath.Glob(filepath.Join(e.root, ".karya", "sessions", "*", "threads", "manifest.json"))
	for _, p := range paths {
		var mf threadManifest
		raw, err := osfile.ReadFile(p)
		if err != nil || json.Unmarshal(raw, &mf) != nil {
			continue
		}
		if slices.ContainsFunc(mf.Threads, func(m ThreadMeta) bool { return m.ID == ref }) {
			in[filepath.Base(filepath.Dir(filepath.Dir(p)))] = true
		}
	}
	e.mailMu.Lock()
	rooms := maps.Clone(e.mailrooms)
	e.mailMu.Unlock()
	for s, r := range rooms {
		r.mu.Lock()
		if r.tasks[taskAddr(ref)] != nil {
			in[s] = true
		}
		r.mu.Unlock()
	}
	if len(in) != 1 {
		return ""
	}
	for s := range in {
		return s
	}
	return ""
}

func (te *threadEntry) closeRuntimeLocked() {
	if te.acp != nil {
		_ = te.acp.Close()
		te.acp = nil
	}
	if te.harness != nil {
		if closer, ok := te.harness.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
		te.harness = nil
	}
	te.client = nil
}

func (e *Toolnexus) closeThreads() {
	tm := e.threadMgr()
	tm.mu.Lock()
	var entries []*threadEntry
	for _, st := range tm.sessions {
		for _, te := range st.byID {
			entries = append(entries, te)
		}
	}
	tm.mu.Unlock()

	for _, te := range entries {
		te.mu.Lock()
		cancel := te.cancel
		done := te.done
		te.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
		te.mu.Lock()
		te.closeRuntimeLocked()
		te.mu.Unlock()
	}
}

func (e *Toolnexus) threadChildTools() []tn.Tool {
	tm := e.threadMgr()
	tm.mu.Lock()
	tools := tm.childTools
	tm.mu.Unlock()
	if len(tools) > 0 {
		return tools
	}
	if tk := e.tk.Load(); tk != nil {
		return tk.Tools()
	}
	return nil
}

func (e *Toolnexus) resolveSubagentType(agentName string) (subagentType, []string, error) {
	if strings.TrimSpace(agentName) == "" {
		agentName = "general"
	}
	types := subagentTypes(e.threadChildTools(), agentDirs(e.root))
	names := make([]string, 0, len(types))
	for _, ty := range types {
		names = append(names, ty.Name)
		if ty.Name == agentName {
			return ty, names, nil
		}
	}
	return subagentType{}, names, fmt.Errorf("unknown agent %q (have: %s)", agentName, strings.Join(names, ", "))
}

func (e *Toolnexus) resolveThreadProvider(session, modelRef string, ti *turnInfo, ty subagentType) (Provider, error) {
	return e.resolveSubagentProvider(session, modelRef, ti, ty)
}

func (te *threadEntry) sharedHooks(e *Toolnexus) *tn.Hooks {
	get := func() *tn.Hooks {
		te.mu.Lock()
		h := te.curHooks
		te.mu.Unlock()
		if h == nil {
			return &tn.Hooks{}
		}
		return h
	}
	return &tn.Hooks{
		BeforeLLM: func(_ context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			te.mu.Lock()
			p, key, style := te.provider, threadStoreKey(te.meta.Session, te.meta.ID), te.provider.Style
			if te.meta.Harness == HarnessFreehand {
				style = partStyle
			}
			te.mu.Unlock()
			return e.inlineAs(style, key, p, ev, nil), nil // images its prompts may carry
		},
		BeforeTool: func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
			if f := get().BeforeTool; f != nil {
				ov, err := f(ctx, ev)
				if err != nil || (ov != nil && ov.Result != nil) {
					if ov != nil && ov.Result != nil {
						r := *ov.Result
						r.Output = sysprompt.Defang(r.Output)
						ov = &tn.ToolOverride{Args: ov.Args, Result: &r}
					}
					return ov, err
				}
				return ov, nil
			}
			return nil, nil
		},
		AfterLLM: func(ctx context.Context, ev tn.AfterLLMEvent) error {
			if f := get().AfterLLM; f != nil {
				return f(ctx, ev)
			}
			return nil
		},
		AfterRound: func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
			if f := get().AfterRound; f != nil {
				return f(ctx, ev)
			}
			return nil, nil
		},
		AfterTool: func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			te.mu.Lock()
			p := te.provider
			te.mu.Unlock()
			ov := capResult(defangResult(ev.Result, redact(p, ev.Result)), ev.Result)
			if f := get().AfterTool; f != nil {
				if ov != nil && ov.Result != nil {
					ev.Result = *ov.Result
				}
				hov, err := f(ctx, ev)
				if err != nil {
					return hov, err
				}
				if hov != nil {
					return hov, nil
				}
			}
			return ov, nil
		},
	}
}

// errThreadCodeMode refuses a Code Mode thread. A thread's client has no
// REPL session of its own, and a script would reach every tool, past the
// agent type's allowlist; it used to run as a standard thread while
// reporting harness=codemode.
var errThreadCodeMode = errors.New("threads do not run the codemode harness: spawn the thread with --harness standard or freehand")

func (e *Toolnexus) ensureThreadClient(ctx context.Context, te *threadEntry, ty subagentType, p Provider, mode string) error {
	te.mu.Lock()
	defer te.mu.Unlock()

	workDir := e.root
	if te.meta.Worktree != "" {
		workDir = te.meta.Worktree
	}

	if te.toolkit == nil {
		if te.meta.Style == ThreadStyleFork && te.meta.Worktree == "" {
			if coordTK := e.tk.Load(); coordTK != nil {
				te.toolkit = coordTK
			}
		}
		if te.toolkit == nil {
			tk, err := tn.CreateToolkit(ctx, tn.Options{Builtins: false})
			if err != nil {
				return fmt.Errorf("thread toolkit: %w", err)
			}
			if te.meta.Worktree != "" {
				// Isolated worktree: bind built-in file/shell tools to workDir while
				// preserving the agent type's tool allowlist and any non-builtin tools.
				wtBuiltins := tn.SelectBuiltins(tn.BuiltinsConfig{BaseDir: workDir, NotebookEdit: true, Background: tn.NewBackgroundShells()})
				byName := map[string]tn.Tool{}
				for i, bt := range wtBuiltins {
					bt = fixTool(bt, workDir)
					wtBuiltins[i], byName[bt.Name] = bt, bt
				}
				var scoped []tn.Tool
				if len(ty.Tools) > 0 {
					for _, t := range ty.Tools {
						if bt, ok := byName[t.Name]; ok {
							scoped = append(scoped, bt)
						} else {
							scoped = append(scoped, t)
						}
					}
				} else {
					scoped = wtBuiltins
				}
				tk.Register(scoped...)
			} else {
				tk.Register(ty.Tools...)
			}
			// A fork on the coordinator's own toolkit gets neither: its tools
			// must stay the coordinator's for the prompt cache. It has the
			// conversation already, and thread_send thread="main".
			ctxTool, parentTool := e.sessionContextTool(), e.messageParentTool()
			ctxTool.Source, parentTool.Source = tn.SourceCustom, tn.SourceCustom // freehand's tn-tool leaves builtins out
			tk.Register(ctxTool, parentTool)
			te.toolkit = tk
		}
	}
	if len(p.Exec) > 0 {
		te.provider = p
		return nil
	}
	if te.client != nil {
		return nil
	}

	te.provider = p
	hooks := te.sharedHooks(e)
	storeKey := threadStoreKey(te.meta.Session, te.meta.ID)
	sysPrompt := ty.Soul
	if len(p.ACP) == 0 { // an ACP agent has its own tools and cannot call these
		sysPrompt += sessionContextSoul + messageParentSoul
	}
	if te.meta.Harness == HarnessFreehand {
		sysPrompt += " Call session_context and message_parent through tn-tool."
	}
	if te.meta.Style == ThreadStyleFork {
		sysPrompt = e.sessionPrompt(te.meta.Session, p).System
	}

	if len(p.ACP) > 0 {
		agentMode, modeArgs := p.ACPModes[0], p.ACPModeArgs[0]
		if mode == ModeBypass {
			agentMode, modeArgs = p.ACPModes[1], p.ACPModeArgs[1]
		}
		argv := proctree.Guard(append(append([]string{p.ACP[0]}, modeArgs...), p.ACP[1:]...))
		acp, err := tn.LoadACP(ctx, tn.ACPOptions{
			Command: argv[0],
			Args:    argv[1:],
			Env:     p.ACPEnv,
			Cwd:     workDir,
			Mode:    agentMode,
			Model:   acpModel(p.Model),
			Stderr:  logWriter{prefix: "karyad: thread " + te.meta.ID + " acp: "},

			OnPermission: e.acpThreadPermission(te, p, storeKey), PermissionTimeout: acpTurnLimit,
		})
		if err != nil {
			return fmt.Errorf("%s: start ACP agent: %w", p.label(), err)
		}
		te.acp = acp
		e.learnACPImages(p, acp)
		generate, stream := e.meterACP(storeKey, roleThread, p, te.acpThreadGenerate(p, storeKey, acp)) // usage ledger (usage_acp.go)
		te.client = tn.CreateInProcessClient(tn.InProcessOptions{
			Model:          p.Model,
			Generate:       generate,
			GenerateStream: stream,
			Store:          e.store,
			SystemPrompt:   sysPrompt,
			MaxTurns:       e.maxTurns,
			Hooks:          hooks,
		})
		return nil
	}

	if te.meta.Harness == HarnessCodeMode { // never a silent standard thread
		return errThreadCodeMode
	}
	var harness tn.Harness
	if te.meta.Harness != "" && te.meta.Harness != HarnessStandard {
		var err error
		prov, _, _ := strings.Cut(p.Ref, "/")
		harness, err = buildHarness(te.meta.Harness, workDir, harnessOpts{
			noImages:      func() bool { return e.noInline(storeKey) },
			hooks:         hooks,
			provider:      prov,
			model:         p.Model,
			contextWindow: p.shownWindow(),
		})
		if err != nil {
			return fmt.Errorf("harness %s: %w", te.meta.Harness, err)
		}
		te.harness = harness
	}

	key := p.KeyValue
	if p.NoKey && key == "" {
		key = "no-key"
	}

	te.client = tn.CreateClient(tn.ClientOptions{
		BaseURL:      p.BaseURL,
		Style:        p.Style,
		Model:        p.Model,
		APIKeyEnv:    p.KeyEnv,
		APIKey:       key,
		Headers:      p.Headers,
		SystemPrompt: sysPrompt,
		MaxTurns:     e.maxTurns,
		Store:        e.store,
		Harness:      harness,
		WaitForCtx: func(wctx context.Context, r tn.Request) (tn.Answer, error) {
			te.mu.Lock()
			ask := te.ask
			prevStatus := te.meta.Status
			if ask != nil {
				te.meta.Status = ThreadStatusWaitingApproval
			}
			te.mu.Unlock()
			if ask == nil {
				return tn.Answer{ID: r.ID, Ok: false, Reason: "no client to ask"}, nil
			}
			defer func() {
				te.mu.Lock()
				if te.meta.Status == ThreadStatusWaitingApproval {
					te.meta.Status = prevStatus
				}
				te.mu.Unlock()
			}()
			if err := wctx.Err(); err != nil {
				return tn.Answer{ID: r.ID, Ok: false, Reason: "cancelled"}, err
			}
			return ask(r)
		},
		Hooks:         hooks,
		StopRecovery:  true,
		BodyTransform: modelParams(p, nil),
		HTTPClient:    &http.Client{Transport: e.childTransport(p, storeKey, roleThread)},
	})
	return nil
}

func (e *Toolnexus) threadTurnHooks(te *threadEntry, ti *turnInfo, bg bool, callID string, child childAgent) (*tn.Hooks, func(tn.Request) (tn.Answer, error), TurnHooks) {
	mode := ""
	if ti != nil {
		mode = ti.h.Mode
	}
	var gate func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)
	var waitFor func(tn.Request) (tn.Answer, error)
	if bg || ti == nil {
		if mode != ModeBypass {
			gate = func(_ context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if needsAsk(ev.Hints) {
					return &tn.ToolOverride{Result: &tn.ToolResult{
						IsError: true,
						Output:  "Permission denied: background thread cannot ask the user; run in the foreground or in bypass mode.",
					}}, nil
				}
				return nil, nil
			}
		}
		if ti != nil {
			asks := gate
			hooked := e.toolGate(ti.session, te.provider, TurnHooks{Mode: mode, Command: ti.h.Command})
			gate = func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
				if asks != nil {
					if ov, err := asks(ctx, ev); err != nil || ov != nil {
						return ov, err
					}
				}
				if hooked == nil {
					return nil, nil
				}
				return hooked(ctx, ev)
			}
		}
	} else {
		gate = ti.gate
		waitFor = ti.h.WaitFor
	}

	te.mu.Lock()
	tid := te.meta.ID
	agentName := te.meta.Agent
	te.mu.Unlock()

	report := func(c ChildEvent) {
		if !bg && ti != nil && ti.h.OnChild != nil {
			c.Parent = callID
			c.ThreadID = tid
			c.Agent = agentName
			ti.h.OnChild(c)
		}
	}

	hk := &tn.Hooks{
		BeforeTool: func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
			report(ChildEvent{Kind: "tool_call", ID: ev.ID, Tool: ev.Name, Args: ev.Args})
			if r := e.childCall(ctx, ti, child, ev); r != nil {
				return &tn.ToolOverride{Result: r}, nil
			}
			if gate != nil {
				return gate(ctx, ev)
			}
			return nil, nil
		},
		AfterLLM: func(_ context.Context, ev tn.AfterLLMEvent) error {
			if txt := respText(ev.Response); txt != "" {
				report(ChildEvent{Kind: "text", Text: txt})
			}
			if u := respUsage(ev.Response); u != nil {
				uo, _ := ev.Response["usage"].(map[string]any)
				report(ChildEvent{Kind: "usage", Usage: u, Context: contextOf(uo)})
			}
			return nil
		},
		AfterTool: func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
			report(ChildEvent{Kind: "tool_result", ID: ev.ID, Tool: ev.Name, Output: ev.Result.Output, IsError: ev.Result.IsError})
			if ti != nil {
				return e.postTool(ctx, ti.session, te.provider, ti.h, ev, map[string]any{"agent_id": tid, "agent_type": agentName, "thread_id": tid})
			}
			return nil, nil
		},
		AfterRound: func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
			return roundMail(ctx, e.mail(child.session), tid, ev, e.maxTurns), nil
		},
	}

	childTH := TurnHooks{Mode: mode, WaitFor: waitFor}
	return hk, waitFor, childTH
}

type threadTurnUsage struct {
	Turns        int
	ToolCalls    int
	InputTokens  int
	OutputTokens int
	Duration     time.Duration
}

type threadTurnOutcome struct {
	Status       string // completed | failed | killed | blocked | incomplete
	LimitHit     string
	VerifyStatus string // pass | fail | ""
	VerifyOutput string
	Output       string
	Err          error
	Usage        threadTurnUsage
	More         bool // messages left unread may start another turn
}

func runThreadVerify(dir, cmdStr string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := shell.Command(ctx, cmdStr)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	snippet := firstLineSummary(string(out), 240)
	if err != nil {
		if snippet == "" {
			snippet = err.Error()
		}
		return "fail", snippet
	}
	return "pass", snippet
}

func formatThreadNotification(tid, tname string, res threadTurnOutcome) string {
	status := res.Status
	if status == "" {
		status = "completed"
	}
	res.Output = mailText(res.Output) // a prompt to the main agent: it cannot pose as a message
	summary := firstLineSummary(res.Output, 140)
	if res.LimitHit != "" {
		summary = fmt.Sprintf("stopped at budget limit %s", res.LimitHit)
	} else if res.Err != nil && summary == "" {
		summary = firstLineSummary(res.Err.Error(), 140)
	}
	if summary == "" {
		summary = status
	}
	body := res.Output
	if res.LimitHit != "" {
		if body != "" {
			body = fmt.Sprintf("incomplete (%s)\n\n%s", res.LimitHit, body)
		} else {
			body = fmt.Sprintf("incomplete (%s): budget limit reached; partial transcript preserved.", res.LimitHit)
		}
	} else if res.Err != nil {
		body = mailText(res.Err.Error())
	}
	usageLine := fmt.Sprintf("turns=%d tool_calls=%d tokens=%din/%dout duration=%dms",
		res.Usage.Turns, res.Usage.ToolCalls, res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.Duration.Milliseconds())
	header := fmt.Sprintf("[thread %s (%s) status=%s", tid, tname, status)
	if res.LimitHit != "" {
		header += " limit=" + res.LimitHit
	}
	if res.VerifyStatus != "" {
		header += " verify=" + res.VerifyStatus
	}
	header += fmt.Sprintf(" | summary=%s | %s]", summary, usageLine)
	return header + "\n\n" + body
}

func firstLineSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > maxLen && maxLen > 3 {
		return s[:maxLen-3] + "..."
	}
	return s
}

// runThreadTurn executes one turn on te. For background=false it blocks until
// completion (or auto-backgrounds after threadAutoBgDelay when a notifier is
// available). For background=true it starts the turn in a goroutine and returns
// immediately, emitting exactly one completion notification per terminal state.
//
// The turn starts with the thread's unread messages, then prompt; with
// neither, nothing runs. A turn that is already running, or being set up,
// refuses it with errThreadBusy.
func (e *Toolnexus) runThreadTurn(parentCtx context.Context, te *threadEntry, prompt string, ti *turnInfo, bg bool, callID string) (string, error) {
	te.mu.Lock()
	if te.meta.Status == ThreadStatusArchived {
		id := te.meta.ID
		te.mu.Unlock()
		return "", fmt.Errorf("thread %s is archived", id)
	}
	if te.claimed || te.meta.Status.busy() {
		te.mu.Unlock()
		return "", errThreadBusy
	}
	te.claimed = true
	claimed := true // until the turn runs: from then its status says so
	defer func() {
		if claimed {
			te.mu.Lock()
			te.claimed = false
			te.mu.Unlock()
		}
	}()
	session := te.meta.Session
	agentName := te.meta.Agent
	modelRef := te.meta.Model
	style := te.meta.Style
	budget := te.meta.Budget
	te.mu.Unlock()

	ty, _, err := e.resolveSubagentType(agentName)
	if err != nil {
		return "", err
	}
	var p Provider
	if style == ThreadStyleFork && ti != nil && ti.p.Model != "" {
		p = ti.p
	} else {
		p, err = e.resolveThreadProvider(session, modelRef, ti, ty)
		if err != nil {
			return "", err
		}
	}
	mode := ""
	if ti != nil {
		mode = ti.h.Mode
	}
	initCtx := parentCtx
	if bg || initCtx == nil {
		initCtx = context.Background()
	}
	if err := e.ensureThreadClient(initCtx, te, ty, p, mode); err != nil {
		return "", err
	}
	var notes, images []string
	te.mu.Lock()
	dirs, storeKey := te.meta.mentionDirs(e.root), threadStoreKey(session, te.meta.ID)
	te.mu.Unlock()
	if ti != nil && ti.typed {
		prompt, notes = AttachMentions(dirs, prompt)
		images = PromptImages(prompt)
	} else { // the model wrote it: only files the user named in the session
		images = e.namedImages(session, prompt)
	}
	if ti != nil && ti.h.OnNotice != nil {
		te.mu.Lock()
		name := te.meta.Name
		te.mu.Unlock()
		for _, n := range notes {
			ti.h.OnNotice("thread " + name + ": " + n)
		}
		e.noteImages(storeKey, p, prompt, images, func(s string) { ti.h.OnNotice("thread " + name + ": " + s) })
	}

	var host *Host
	if ti != nil {
		host = ti.h.Host
	}
	tm := e.threadMgr()
	tm.mu.Lock()
	notifyFn := tm.notify
	tm.mu.Unlock()
	canNotify := notifyFn != nil || (host != nil && host.S != nil)
	autoBgDelay := e.threadAutoBgDelay()
	mayAutoBg := !bg && canNotify && autoBgDelay > 0

	baseCtx := parentCtx
	if bg || mayAutoBg || baseCtx == nil {
		baseCtx = context.Background()
	}
	var turnCtx context.Context
	var cancel context.CancelFunc
	if budget.MaxWallSeconds > 0 {
		turnCtx, cancel = context.WithTimeout(baseCtx, time.Duration(budget.MaxWallSeconds)*time.Second)
	} else {
		turnCtx, cancel = context.WithCancel(baseCtx)
	}
	// Carry child depth and fork flag into child tool executions.
	childTI := &turnInfo{
		session: session,
		p:       p,
		depth:   te.meta.Depth,
		inFork:  style == ThreadStyleFork || (ti != nil && ti.inFork),
		from:    mailSender{ID: te.meta.ID},
		thread:  te,
	}
	if ti != nil {
		childTI.h = ti.h
		childTI.gate = ti.gate
	}
	turnCtx = context.WithValue(turnCtx, turnKey{}, childTI)
	turnCtx = withAgentIdentity(turnCtx, te.meta.ID, agentName)
	done := make(chan struct{})

	var (
		usageMu    sync.Mutex
		turnUsage  threadTurnUsage
		limitHit   atomic.Value // string
		wasBlocked atomic.Bool
	)
	triggerBudget := func(name string) {
		if limitHit.CompareAndSwap(nil, name) {
			cancel()
		}
	}

	// The turn starts with what waits in the thread's mailbox (mailbox.go).
	mail := e.mail(session)
	history := e.savedText(threadStoreKey(session, te.meta.ID))
	if ms := mail.takeNew(te.meta.ID, history); len(ms) > 0 {
		prompt = strings.TrimSpace(renderMail(ms) + "\n\n" + prompt)
	}
	if prompt == "" {
		cancel()
		return "", nil
	}
	prompt = notMail(prompt)
	e.markImages(storeKey, prompt, images) // the text as it is sent; a file only a message names is not in images
	child := childAgent{from: childTI.from, session: session, mode: mode, host: host, thread: te}
	var asked chan string // a foreground turn's question, for the caller
	if mayAutoBg {
		asked = make(chan string, 1)
	}

	// Auto-arm observers declared on the agent definition (max 4, no chaining).
	var obs []*armedObserver
	if len(ty.Observers) > 0 && (ti == nil || !ti.inObserver) {
		var gate func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)
		if ti != nil {
			gate = ti.gate
		}
		obs, _ = e.armObservers(initCtx, observerArmSpec{
			Session:         session,
			ObservedID:      te.meta.ID,
			ObserverNames:   ty.Observers,
			ObserverMessage: ty.ObserverMessage,
			Target:          ObserverTargetCoordinator,
			TargetEntry:     te,
			Provider:        p,
			Mode:            mode,
			Host:            host,
			Gate:            gate,
			Depth:           te.meta.Depth,
			InObserver:      false,
		})
	}

	var digestMu sync.Mutex
	var digest ObserverDigest
	digest.UserMessage = prompt

	hk, waitFor, childTH := e.threadTurnHooks(te, ti, bg, callID, child)
	origAfterLLM := hk.AfterLLM
	usageKey := threadStoreKey(session, te.meta.ID)
	e.turnUse.Delete(usageKey)
	hk.AfterLLM = func(ctx context.Context, ev tn.AfterLLMEvent) error {
		if len(obs) > 0 {
			if txt := respText(ev.Response); txt != "" {
				digestMu.Lock()
				if digest.AssistantText != "" {
					digest.AssistantText += "\n"
				}
				digest.AssistantText += txt
				digestMu.Unlock()
			}
		}
		usageMu.Lock()
		turnUsage.Turns++
		if u, ok := e.TurnUsage(usageKey); ok { // the event of a streamed call has no usage (callusage.go)
			turnUsage.InputTokens, turnUsage.OutputTokens = u.PromptTokens, u.CompletionTokens
		}
		tCnt := turnUsage.Turns
		tokTotal := turnUsage.InputTokens + turnUsage.OutputTokens
		usageMu.Unlock()
		if budget.MaxTurns > 0 && tCnt >= budget.MaxTurns {
			triggerBudget("max_turns")
		}
		if budget.MaxTokens > 0 && tokTotal >= budget.MaxTokens {
			triggerBudget("max_tokens")
		}
		if origAfterLLM != nil {
			return origAfterLLM(ctx, ev)
		}
		return nil
	}
	origAfterTool := hk.AfterTool
	hk.AfterTool = func(ctx context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
		if len(obs) > 0 {
			digestMu.Lock()
			digest.ToolCalls = append(digest.ToolCalls, ev.Name)
			digest.ToolResults = append(digest.ToolResults, firstLineSummary(ev.Result.Output, 400))
			if ev.Name == "skill" {
				digest.GuidanceLoaded = append(digest.GuidanceLoaded, firstLineSummary(ev.Result.Output, 120))
			}
			digestMu.Unlock()
		}
		if ev.Result.IsError && strings.Contains(ev.Result.Output, "Permission denied") {
			wasBlocked.Store(true)
		}
		usageMu.Lock()
		turnUsage.ToolCalls++
		tcCnt := turnUsage.ToolCalls
		usageMu.Unlock()
		if budget.MaxToolCalls > 0 && tcCnt >= budget.MaxToolCalls {
			triggerBudget("max_tool_calls")
		}
		if origAfterTool != nil {
			return origAfterTool(ctx, ev)
		}
		return nil, nil
	}

	te.mu.Lock()
	claimed, te.claimed = false, false
	te.meta.Status = ThreadStatusRunning
	te.meta.ObserverCount = len(obs)
	te.meta.LastError = ""
	te.meta.LimitHit = ""
	te.meta.UpdatedAt = time.Now().UTC()
	te.cancel = cancel
	te.done = done
	te.curHooks = hk
	te.ask = waitFor
	te.mode = mode
	te.fg, te.fgAsk = !bg, asked
	tid := te.meta.ID
	tname := te.meta.Name
	client := te.client
	tk := te.toolkit
	acp := te.acp
	te.mu.Unlock()
	e.saveThreadManifest(session)
	e.emitThread(te, wire.KindThreadStatus, host)

	started := time.Now()
	var turnH TurnHooks
	if ti != nil {
		turnH = ti.h
	}
	execTurn := func() threadTurnOutcome {
		e.fireSubagentStart(turnCtx, session, p, turnH, tid, agentName)
		defer close(done)
		defer cancel()
		defer func() {
			if len(obs) > 0 {
				digestMu.Lock()
				d := digest
				d.TurnEnded = true
				digestMu.Unlock()
				e.deliverObserverDigest(obs, d)
				e.waitObservers(obs, 5*time.Second)
				e.stopObservers(obs)
			}
		}()

		var before []any
		if e.store != nil && acp == nil && len(p.Exec) == 0 {
			before, _ = e.store.Get(storeKey)
		}

		var rec *acpTurn
		if acp != nil {
			rec = &acpTurn{byID: map[string]*acpCall{}}
			te.mu.Lock()
			te.acpRec = rec
			te.mu.Unlock()
		}

		var ch <-chan tn.StreamEvent
		var serr error
		if len(p.Exec) > 0 {
			ch = e.runExec(turnCtx, storeKey, prompt, p, childTH)
		} else {
			ch, serr = client.StreamWithID(turnCtx, prompt, tk, storeKey)
		}

		var reply strings.Builder
		var runErr error
		finished := false
		if serr != nil {
			runErr = serr
		} else {
			for ev := range ch {
				finished = finished || ev.Type == "done"
				switch ev.Type {
				case "text":
					reply.WriteString(ev.Delta)
				case "done":
					if ev.Result != nil {
						if reply.Len() == 0 && ev.Result.Text != "" {
							reply.WriteString(ev.Result.Text)
						}
						if ev.Result.Usage.PromptTokens > 0 || ev.Result.Usage.CompletionTokens > 0 {
							usageMu.Lock()
							if turnUsage.InputTokens == 0 && turnUsage.OutputTokens == 0 {
								turnUsage.InputTokens = ev.Result.Usage.PromptTokens
								turnUsage.OutputTokens = ev.Result.Usage.CompletionTokens
							}
							usageMu.Unlock()
						}
					}
				case "error":
					if ev.Err != nil {
						runErr = ev.Err
						if e.store != nil && acp == nil && len(p.Exec) == 0 { // a refused image must not fail every later turn too
							runErr = e.repairAfterReject(storeKey, p, before, ev.Err)
						}
					}
				}
			}
		}

		if rec != nil && serr == nil && !finished { // as the main session's (acpStream)
			cause := "interrupted"
			if runErr != nil && turnCtx.Err() == nil {
				cause = clip(runErr.Error(), acpRecordOut)
			}
			rec.wg.Wait()
			e.saveFailedACP(storeKey, rec, cause)
		}

		if budget.MaxWallSeconds > 0 && errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
			limitHit.CompareAndSwap(nil, "max_wall_time")
		}
		e.refused.Delete(storeKey)
		hit, _ := limitHit.Load().(string)
		cancelled := turnCtx.Err() != nil && hit == ""
		if cancelled && e.store != nil && acp == nil && len(p.Exec) == 0 {
			// Restore pre-turn history so an interrupted tool call never leaves
			// a dangling tool_call without a tool_result on the next turn.
			_ = e.store.Save(storeKey, before)
		}
		mail.settle(tid, runErr == nil && !cancelled && hit == "", history)

		out := strings.TrimSpace(reply.String())
		usageMu.Lock()
		u := turnUsage
		u.Duration = time.Since(started)
		if u.Turns == 0 && (out != "" || runErr == nil) {
			u.Turns = 1
		}
		usageMu.Unlock()

		var status string
		te.mu.Lock()
		te.cancel = nil
		te.done = nil
		te.curHooks = nil
		te.ask = nil
		te.fg, te.fgAsk = false, nil
		te.meta.Question = ""
		te.meta.UpdatedAt = time.Now().UTC()
		verifyCmd := strings.TrimSpace(te.meta.Verify)
		verifyDir := e.root
		if te.meta.Worktree != "" {
			verifyDir = te.meta.Worktree
		}
		archived := te.meta.Status == ThreadStatusArchived
		switch {
		case hit != "":
			status = "incomplete"
			if !archived {
				te.meta.Status = ThreadStatusIncomplete
				te.meta.LimitHit = hit
				te.meta.LastError = fmt.Sprintf("incomplete: budget limit reached (%s)", hit)
				if out != "" {
					te.meta.LastReply = out
				}
			}
		case cancelled:
			status = "killed"
			if !archived {
				te.meta.Status = ThreadStatusIdle
				te.meta.LastError = ""
			}
		case runErr != nil:
			status = "failed"
			if wasBlocked.Load() {
				status = "blocked"
			}
			if !archived {
				te.meta.Status = ThreadStatusError
				te.meta.LastError = runErr.Error()
			}
		default:
			status = "completed"
			if wasBlocked.Load() && out == "" {
				status = "blocked"
			}
			if !archived {
				te.meta.Status = ThreadStatusIdle
				te.meta.Turns++
				te.meta.LastReply = out
				te.meta.LastError = ""
			}
		}
		te.mu.Unlock()

		var verifyStatus, verifyOut string
		if status == "completed" && verifyCmd != "" {
			verifyStatus, verifyOut = runThreadVerify(verifyDir, verifyCmd)
			te.mu.Lock()
			te.meta.VerifyStatus = verifyStatus
			te.meta.VerifyOutput = verifyOut
			te.mu.Unlock()
		}
		e.saveThreadManifest(session)
		if !archived { // archiving has its own event
			e.emitThread(te, wire.KindThreadStatus, host)
		}
		e.fireSubagentStop(context.Background(), session, p, turnH, tid, agentName, u.InputTokens, u.OutputTokens, u.ToolCalls, u.Duration)

		res := threadTurnOutcome{Status: status, LimitHit: hit, VerifyStatus: verifyStatus, VerifyOutput: verifyOut, Output: out, Usage: u}
		// Messages that came too late for this turn start the next one. After
		// an interrupt or a failure they wait: starting again would undo the
		// one and repeat the other.
		res.More = !archived && !cancelled && (runErr == nil || hit != "")
		if cancelled {
			res.Err = context.Canceled
		} else if runErr != nil && hit == "" {
			res.Err = runErr
		}
		return res
	}

	var notifyOnce sync.Once
	deliverNotification := func(res threadTurnOutcome) {
		notifyOnce.Do(func() {
			msg := formatThreadNotification(tid, tname, res)
			if notifyFn != nil {
				notifyFn(session, msg, mode)
				return
			}
			if host != nil && host.S != nil {
				if _, ierr := host.S.Inject(host.Session, msg, host.Mode); ierr != nil {
					log.Printf("karyad: session %s: thread %s done but could not report: %v", session, tid, ierr)
				}
			}
		})
	}

	// next starts a turn for messages the finished one did not read. A send
	// that starts one first takes them along, and this finds the thread busy.
	next := func(res threadTurnOutcome) {
		for res.More && mail.waiting(tid) > 0 {
			if _, err := e.runThreadTurn(context.Background(), te, "", ti, true, callID); err != nil {
				if !errors.Is(err, errThreadBusy) {
					logf("%s: thread %s could not start a turn for its messages: %v", session, tid, err)
				}
				return
			}
		}
	}

	if bg {
		go func() {
			res := execTurn()
			deliverNotification(res)
			next(res)
		}()
		return "", nil
	}

	if mayAutoBg {
		resCh := make(chan threadTurnOutcome, 1)
		var left atomic.Bool // set once, by whichever comes first: the turn's end or the caller leaving
		go func() {
			res := execTurn()
			if left.CompareAndSwap(false, true) {
				resCh <- res
			} else {
				deliverNotification(res)
			}
			next(res)
		}()
		question := func(q string) (string, error) {
			return fmt.Sprintf("Thread %s (%s) asks:\n%s\n\nIt is waiting and now runs in the background. Answer with thread_send thread=%q; its completion notification arrives automatically.", tid, tname, q, tid), nil
		}
		timer := time.NewTimer(autoBgDelay)
		defer timer.Stop()
		select {
		case res := <-resCh:
			return formatForegroundOutcome(res)
		case q := <-asked:
			if !left.CompareAndSwap(false, true) {
				return formatForegroundOutcome(<-resCh)
			}
			return question(q)
		case <-timer.C:
			if !left.CompareAndSwap(false, true) {
				return formatForegroundOutcome(<-resCh)
			}
			te.mu.Lock()
			te.fg, te.fgAsk = false, nil // from here a question goes to the main agent's mailbox
			te.mu.Unlock()
			select {
			case q := <-asked:
				return question(q)
			default:
			}
			return fmt.Sprintf("Thread %s (%s) moved to background after %v. A single completion notification will arrive automatically; do not poll.", tid, tname, autoBgDelay), nil
		}
	}

	res := execTurn()
	go next(res)
	return formatForegroundOutcome(res)
}

func formatForegroundOutcome(res threadTurnOutcome) (string, error) {
	res.Output = mailText(res.Output)
	if res.LimitHit != "" {
		if res.Output != "" {
			return fmt.Sprintf("incomplete (%s)\n%s", res.LimitHit, res.Output), nil
		}
		return fmt.Sprintf("incomplete (%s): budget limit reached; partial transcript preserved.", res.LimitHit), nil
	}
	if res.Err != nil {
		return "", res.Err
	}
	if res.VerifyStatus != "" {
		line := fmt.Sprintf("[verify=%s", res.VerifyStatus)
		if res.VerifyOutput != "" {
			line += ": " + res.VerifyOutput
		}
		line += "]"
		if res.Output != "" {
			return res.Output + "\n" + line, nil
		}
		return line, nil
	}
	return res.Output, nil
}

func (e *Toolnexus) threadTools(childTools []tn.Tool) []tn.Tool {
	tm := e.threadMgr()
	tm.mu.Lock()
	tm.childTools = append([]tn.Tool(nil), childTools...)
	tm.mu.Unlock()

	types := subagentTypes(childTools, agentDirs(e.root))
	agentNames := make([]string, 0, len(types))
	for _, ty := range types {
		agentNames = append(agentNames, ty.Name)
	}

	return []tn.Tool{
		e.threadSpawnTool(agentNames),
		e.threadSendTool(),
		e.threadListTool(),
		e.threadReadTool(),
		e.threadInterruptTool(),
		e.threadArchiveTool(),
	}
}

func turnContextInfo(tc *tn.ToolContext) (*turnInfo, string, context.Context, string) {
	if tc == nil {
		return nil, "default", context.Background(), ""
	}
	ctx := tc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ti, _ := ctx.Value(turnKey{}).(*turnInfo)
	session := "default"
	if ti != nil && ti.session != "" {
		session = ti.session
	}
	return ti, session, ctx, tc.CallID
}

func (e *Toolnexus) threadSpawnTool(agentNames []string) tn.Tool {
	return tn.Tool{
		Name:        "thread_spawn",
		Description: "Create a persistent, resumable child agent thread and run its first turn. Supports style=fresh (default, isolated) or style=fork (inherits coordinator conversation, exact tools, and model for prompt-cache sharing; cannot fork inside a fork). Background threads deliver one completion notification automatically — do not poll thread_read mid-flight.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"prompt"},
			"properties": map[string]any{
				"name":             map[string]any{"type": "string", "description": "Optional short name for the thread (e.g. reviewer, backend)."},
				"agent":            map[string]any{"type": "string", "enum": agentNames, "description": "Sub-agent type (default general; ignored when style=fork)."},
				"style":            map[string]any{"type": "string", "enum": []string{ThreadStyleFresh, ThreadStyleFork}, "description": "Context style: fresh (default) or fork (inherits coordinator conversation, tools, and model)."},
				"isolation":        map[string]any{"type": "string", "enum": []string{ThreadIsolationShared, ThreadIsolationWorktree}, "description": "Workspace isolation: shared (default) or worktree (isolated git worktree; refuses loudly if unavailable)."},
				"model":            map[string]any{"type": "string", "description": "Optional model override (ignored when style=fork)."},
				"harness":          map[string]any{"type": "string", "enum": []string{HarnessStandard, HarnessFreehand}, "description": "Optional harness: standard or freehand (a thread cannot run codemode; ignored when style=fork)."},
				"background":       map[string]any{"type": "boolean", "description": "Run in the background and return immediately (default true; pass false for foreground). Completion arrives automatically."},
				"max_turns":        map[string]any{"type": "integer", "description": "Optional turn budget for this thread (stops with incomplete + max_turns)."},
				"max_tool_calls":   map[string]any{"type": "integer", "description": "Optional tool-call budget for this thread (stops with incomplete + max_tool_calls)."},
				"max_tokens":       map[string]any{"type": "integer", "description": "Optional token budget for this thread (stops with incomplete + max_tokens)."},
				"max_wall_seconds": map[string]any{"type": "integer", "description": "Optional wall-clock budget in seconds (stops with incomplete + max_wall_time)."},
				"verify":           map[string]any{"type": "string", "description": "Optional host-side post-turn verification command run in the thread's cwd (records verify=pass|fail)."},
				"prompt":           map[string]any{"type": "string", "description": "Initial prompt/task for the thread."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			prompt, _ := args["prompt"].(string)
			if strings.TrimSpace(prompt) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_spawn requires a prompt"}, nil
			}
			name, _ := args["name"].(string)
			agentName, _ := args["agent"].(string)
			styleArg, _ := args["style"].(string)
			isolationArg, _ := args["isolation"].(string)
			modelRef, _ := args["model"].(string)
			harnessArg, _ := args["harness"].(string)
			bg := boolArgDefault(args, "background", true)

			style := strings.ToLower(strings.TrimSpace(styleArg))
			if style == "" {
				style = ThreadStyleFresh
			}
			if style != ThreadStyleFresh && style != ThreadStyleFork {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("unknown thread style %q (want: fresh, fork)", styleArg)}, nil
			}
			isolation := strings.ToLower(strings.TrimSpace(isolationArg))
			if isolation == "" {
				isolation = ThreadIsolationShared
			}
			if isolation != ThreadIsolationShared && isolation != ThreadIsolationWorktree {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("unknown thread isolation %q (want: shared, worktree)", isolationArg)}, nil
			}

			ti, session, ctx, callID := turnContextInfo(tc)
			parentDepth := 0
			if ti != nil {
				parentDepth = ti.depth
			}
			if style == ThreadStyleFork && ti != nil && ti.inFork {
				return tn.ToolResult{IsError: true, Output: "cannot fork inside a fork thread (no-fork-inside-fork guard)"}, nil
			}
			limits := e.threadLimits()
			if parentDepth+1 > limits.MaxSpawnDepth {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("thread spawn depth limit exceeded (max_depth=%d)", limits.MaxSpawnDepth)}, nil
			}
			if live := e.liveThreadCount(session); live >= limits.MaxLiveThreads {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("thread concurrency limit exceeded (max_live_threads=%d, live=%d)", limits.MaxLiveThreads, live)}, nil
			}

			var hMode string
			var ty subagentType
			var p Provider
			var err error
			if style == ThreadStyleFork {
				// Fork ignores model/harness/agent overrides to share the coordinator's prompt cache.
				hMode = HarnessStandard
				ty, _, err = e.resolveSubagentType("general")
				if err != nil {
					return tn.ToolResult{IsError: true, Output: err.Error()}, nil
				}
				if ti != nil && ti.p.Model != "" {
					p = ti.p
				} else {
					p, err = e.resolveThreadProvider(session, "", ti, ty)
					if err != nil {
						return tn.ToolResult{IsError: true, Output: err.Error()}, nil
					}
				}
			} else {
				hMode, err = ParseHarness(harnessArg)
				if err == nil && hMode == HarnessCodeMode {
					err = errThreadCodeMode
				}
				if err != nil {
					return tn.ToolResult{IsError: true, Output: err.Error()}, nil
				}
				ty, _, err = e.resolveSubagentType(agentName)
				if err != nil {
					return tn.ToolResult{IsError: true, Output: err.Error()}, nil
				}
				p, err = e.resolveThreadProvider(session, modelRef, ti, ty)
				if err != nil {
					return tn.ToolResult{IsError: true, Output: err.Error()}, nil
				}
				if ownTools(p) {
					hMode = HarnessStandard
				}
			}

			budget := ThreadBudget{
				MaxTurns:       intArg(args, "max_turns"),
				MaxToolCalls:   intArg(args, "max_tool_calls"),
				MaxTokens:      intArg(args, "max_tokens"),
				MaxWallSeconds: intArg(args, "max_wall_seconds"),
			}

			id := newThreadID()
			if name = cleanName(name); name == "" { // it stands in headers the main agent reads
				name = id
			}
			var wtPath, wtBranch, wtRepo, wtBase string
			var wtHook bool
			if isolation == ThreadIsolationWorktree {
				wt, werr := worktree.Create(ctx, e.root, name)
				if werr != nil {
					return tn.ToolResult{IsError: true, Output: fmt.Sprintf("worktree isolation failed (no fallback to shared): %v", werr)}, nil
				}
				wtPath, wtBranch, wtRepo, wtBase, wtHook = wt.Path, wt.Branch, wt.Repo, wt.Base, wt.Hook
			}
			now := time.Now().UTC()
			mode := ""
			if ti != nil {
				mode = ti.h.Mode
			}
			meta := ThreadMeta{
				ID:           id,
				Name:         name,
				Session:      session,
				Agent:        ty.Name,
				Style:        style,
				Depth:        parentDepth + 1,
				Model:        p.label(),
				Harness:      hMode,
				Mode:         mode,
				Status:       ThreadStatusIdle,
				Isolation:    isolation,
				Worktree:     wtPath,
				Branch:       wtBranch,
				WorktreeRepo: wtRepo,
				WorktreeBase: wtBase,
				WorktreeHook: wtHook,
				Budget:       budget,
				Verify:       strings.TrimSpace(stringArg(args["verify"])),
				CreatedAt:    now,
				UpdatedAt:    now,
			}
			te := &threadEntry{meta: meta, provider: p}

			if style == ThreadStyleFork {
				e.copyForkHistory(session, threadStoreKey(session, id), ti)
			}

			st := e.sessionThreadsFor(session)
			tm := e.threadMgr()
			tm.mu.Lock()
			st.order = append(st.order, id)
			st.byID[id] = te
			tm.mu.Unlock()
			e.saveThreadManifest(session)

			out, err := e.runThreadTurn(ctx, te, prompt, ti, bg, callID)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("thread %s (%s) failed: %v", id, meta.Name, err)}, nil
			}
			if bg {
				return tn.ToolResult{Output: fmt.Sprintf("Started thread %s (%s) [style=%s model=%s harness=%s] in background. Completion notification will arrive automatically; do not poll.", id, meta.Name, meta.Style, meta.Model, meta.Harness)}, nil
			}
			return tn.ToolResult{Output: fmt.Sprintf("[thread %s (%s) style=%s model=%s harness=%s]\n%s", id, meta.Name, meta.Style, meta.Model, meta.Harness, out)}, nil
		},
	}
}

func (e *Toolnexus) threadSendTool() tn.Tool {
	return tn.Tool{
		Name:        "thread_send",
		Description: "Send a message to a thread or a running task sub-agent, keeping its conversation. Idle: it starts a turn on it. Working: it reads the message before its next model call, without being interrupted. Waiting on a question: this is the answer.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"thread", "prompt"},
			"properties": map[string]any{
				"thread":     map[string]any{"type": "string", "description": "Thread id or name, a background task's id (bg-N), or, from a forked thread, main."},
				"prompt":     map[string]any{"type": "string", "description": "The message."},
				"background": map[string]any{"type": "boolean", "description": "Idle thread: run the turn in the background and return immediately (default true; pass false for foreground)."},
				"wait":       map[string]any{"type": "boolean", "description": "With thread=main: wait for the answer."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ref, _ := args["thread"].(string)
			prompt, _ := args["prompt"].(string)
			bg := boolArgDefault(args, "background", true)
			if strings.TrimSpace(ref) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_send requires thread"}, nil
			}
			if strings.TrimSpace(prompt) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_send requires prompt"}, nil
			}
			ti, session, ctx, callID := turnContextInfo(tc)
			if strings.TrimSpace(ref) == mailMain {
				if ti == nil || ti.thread == nil {
					return tn.ToolResult{IsError: true, Output: "main is this session's own agent: only a thread can message it"}, nil
				}
				wait, _ := args["wait"].(bool)
				c := childAgent{from: ti.from, session: session, mode: ti.h.Mode, host: ti.h.Host, thread: ti.thread}
				return e.messageParent(ctx, c, prompt, wait, 0), nil
			}
			te, err := e.findThread(session, ref)
			if err != nil {
				if t := e.task(session, ref); t != nil {
					return e.sendToTask(t, ti, prompt), nil
				}
				return tn.ToolResult{IsError: true, Output: err.Error() + ", and no running sub-agent has that id"}, nil
			}
			return e.sendToThread(ctx, te, prompt, ti, bg, callID), nil
		},
	}
}

// errThreadBusy is runThreadTurn's answer when a turn is running: the
// caller leaves a message instead.
var errThreadBusy = errors.New("the thread is already running")

// Send outcomes, in ToolResult.Metadata["delivery"] and ThreadOpResponse.
const (
	deliveryStarted  = "delivered" // it started a turn
	deliveryQueued   = "queued"    // read before the next model call, or by the next turn
	deliveryAnswered = "answered"  // it was the answer to an open question
)

func sentTo(delivery, format string, a ...any) tn.ToolResult {
	return tn.ToolResult{Output: fmt.Sprintf(format, a...), Metadata: map[string]any{"delivery": delivery}}
}

// senderOf is who a message sent in the turn ti is from.
func senderOf(ti *turnInfo) mailSender {
	if ti == nil {
		return mailSender{}
	}
	return ti.from
}

// asMessage is text as it goes to an agent that is working. A message is plain
// text, so an image the user named in it is not attached: its name becomes a
// full path the agent can open, and left tells the user so.
func asMessage(ti *turnInfo, dirs []string, text string) (out, left string) {
	if ti == nil || !ti.typed {
		return text, ""
	}
	out, notes := AttachMentions(dirs, text)
	var names []string
	for _, f := range promptImageFiles(out) {
		names = append(names, filepath.Base(f.path))
	}
	if len(names) > 0 {
		notes = append(notes, strings.Join(names, ", ")+" was not sent as an image: a message to a working agent is text, so it gets the path. To send the image, name it again once the agent is idle.")
	}
	if len(notes) > 0 {
		left = " " + strings.Join(strings.Fields(strings.Join(notes, " ")), " ")
	}
	return out, left
}

// sendToThread delivers text to a thread, whatever it is doing.
func (e *Toolnexus) sendToThread(ctx context.Context, te *threadEntry, text string, ti *turnInfo, bg bool, callID string) tn.ToolResult {
	from := senderOf(ti)
	fail := func(m ThreadMeta, err error) tn.ToolResult {
		return tn.ToolResult{IsError: true, Output: fmt.Sprintf("thread %s (%s): %v", m.ID, m.Name, err)}
	}
	te.mu.Lock()
	dirs := te.meta.mentionDirs(e.root)
	te.mu.Unlock()
	note, left := asMessage(ti, dirs, text)
	counted := false
	for {
		te.mu.Lock()
		meta, p := te.meta, te.provider
		mail := e.mail(meta.Session)
		if from.Kind == mailKindUser {
			mail.userSpoke(meta.ID)
		}
		if from.ID != meta.ID && mail.answer(meta.ID, from, note) {
			te.mu.Unlock()
			return sentTo(deliveryAnswered, "Answered the question of thread %s (%s); it goes on.%s", meta.ID, meta.Name, left)
		}
		// Decided under te.mu, which the turn's end takes too: a message is
		// either in the mailbox before the turn looks for unread ones, or
		// finds the thread idle.
		if te.claimed || meta.Status.busy() {
			about := meta.ID
			if counted {
				about = ""
			}
			_, err := mail.post(meta.ID, from, false, note, about)
			te.mu.Unlock()
			if err != nil {
				return fail(meta, err)
			}
			when := "it reads it before its next model call, without being interrupted"
			switch {
			case len(p.Exec) > 0:
				when = "it runs as one outside command that cannot take messages, so this starts its next turn"
			case len(p.ACP) > 0:
				when = "its agent (ACP) runs its own loop, so it reads this when its current reply ends"
			case meta.Status == ThreadStatusWaitingApproval:
				when = "it is waiting for the user's approval, which a message does not give, and reads this after that"
			}
			return sentTo(deliveryQueued, "Queued for thread %s (%s): %s.%s", meta.ID, meta.Name, when, left)
		}
		te.mu.Unlock()

		if from.agent() && !counted {
			if err := mail.count(meta.ID); err != nil {
				return fail(meta, err)
			}
			counted = true
		}
		out, err := e.runThreadTurn(ctx, te, text, ti, bg, callID)
		switch {
		case errors.Is(err, errThreadBusy):
			continue // it started in between
		case err != nil:
			return fail(meta, err)
		case bg:
			return sentTo(deliveryStarted, "Delivered to thread %s (%s): it started a turn in the background.", meta.ID, meta.Name)
		}
		return sentTo(deliveryStarted, "[thread %s (%s) model=%s harness=%s]\n%s", meta.ID, meta.Name, meta.Model, meta.Harness, out)
	}
}

// sendToTask delivers text to a running task sub-agent.
func (e *Toolnexus) sendToTask(t *liveTask, ti *turnInfo, text string) tn.ToolResult {
	from, mail := senderOf(ti), e.mail(t.session)
	text, left := asMessage(ti, []string{e.root}, text)
	if from.Kind == mailKindUser {
		mail.userSpoke(t.addr)
	}
	if mail.answer(t.addr, from, text) {
		return sentTo(deliveryAnswered, "Answered the question of sub-agent %s; it goes on.%s", t.shown(), left)
	}
	if err := mail.postTask(t, from, text); err != nil {
		return tn.ToolResult{IsError: true, Output: fmt.Sprintf("sub-agent %s: %v", t.shown(), err)}
	}
	return sentTo(deliveryQueued, "Queued for sub-agent %s: it reads it before its next model call. If it finishes first, its report includes the unread message.%s", t.shown(), left)
}

func boolArgDefault(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func stringArg(v any) string {
	s, _ := v.(string)
	return s
}

func (e *Toolnexus) threadListTool() tn.Tool {
	return tn.Tool{
		Name:        "thread_list",
		Description: "List persistent child threads in this session with their status, model, harness, and turn count.",
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"include_archived": map[string]any{"type": "boolean", "description": "Include archived threads (default true)."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			includeArchived := true
			if v, ok := args["include_archived"].(bool); ok {
				includeArchived = v
			}
			_, session, _, _ := turnContextInfo(tc)
			return tn.ToolResult{Output: e.formatThreadList(session, includeArchived)}, nil
		},
	}
}

func (e *Toolnexus) formatThreadList(session string, includeArchived bool) string {
	metas := e.Threads(session)
	mail := e.mail(session)
	var rows []string
	for _, m := range metas {
		if !includeArchived && m.Status == ThreadStatusArchived {
			continue
		}
		line := fmt.Sprintf("%s  %s  status=%s  agent=%s  model=%s  harness=%s  turns=%d",
			m.ID, m.Name, m.Status, m.Agent, m.Model, m.Harness, m.Turns)
		if !m.UpdatedAt.IsZero() {
			line += "  updated=" + m.UpdatedAt.Format(time.RFC3339)
		}
		if n := mail.waiting(m.ID); n > 0 {
			line += fmt.Sprintf("  waiting=%d", n)
		}
		if m.Question != "" {
			line += fmt.Sprintf("  question=%q", m.Question)
		}
		rows = append(rows, line)
	}
	for _, t := range e.liveTasks(session) {
		rows = append(rows, t.row(mail.question(t.addr) != "", mail.waiting(t.addr)))
	}
	if len(rows) == 0 {
		return "no threads"
	}
	return strings.Join(rows, "\n")
}

func (e *Toolnexus) threadReadTool() tn.Tool {
	return tn.Tool{
		Name:        "thread_read",
		Description: "Read a thread's latest reply and transcript tail.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"thread"},
			"properties": map[string]any{
				"thread": map[string]any{"type": "string", "description": "Thread id or name."},
				"tail":   map[string]any{"type": "integer", "description": "Optional number of most recent messages to show (0 = all)."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ref, _ := args["thread"].(string)
			if strings.TrimSpace(ref) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_read requires thread"}, nil
			}
			tail := 0
			switch v := args["tail"].(type) {
			case float64:
				tail = int(v)
			case int:
				tail = v
			}
			_, session, _, _ := turnContextInfo(tc)
			te, err := e.findThread(session, ref)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: err.Error()}, nil
			}
			te.mu.Lock()
			meta := te.meta
			te.mu.Unlock()

			var msgs []any
			if e.store != nil {
				msgs, _ = e.store.Get(threadStoreKey(meta.Session, meta.ID))
			}
			if tail > 0 && len(msgs) > tail {
				msgs = msgs[len(msgs)-tail:]
			}

			var b strings.Builder
			fmt.Fprintf(&b, "thread %s (%s) status=%s agent=%s model=%s harness=%s turns=%d\n",
				meta.ID, meta.Name, meta.Status, meta.Agent, meta.Model, meta.Harness, meta.Turns)
			if meta.LastError != "" {
				fmt.Fprintf(&b, "last_error: %s\n", meta.LastError)
			}
			if rendered := strings.TrimSpace(renderTranscript(msgs)); rendered != "" {
				b.WriteString("\n")
				b.WriteString(rendered)
			} else if meta.LastReply != "" {
				b.WriteString("\n[assistant] ")
				b.WriteString(meta.LastReply)
			} else {
				b.WriteString("\n(no messages yet)")
			}
			return tn.ToolResult{Output: b.String()}, nil
		},
	}
}

func (e *Toolnexus) threadInterruptTool() tn.Tool {
	return tn.Tool{
		Name:        "thread_interrupt",
		Description: "Cancel a running thread's active turn without deleting its conversation history.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"thread"},
			"properties": map[string]any{
				"thread": map[string]any{"type": "string", "description": "Thread id or name."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ref, _ := args["thread"].(string)
			if strings.TrimSpace(ref) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_interrupt requires thread"}, nil
			}
			_, session, _, _ := turnContextInfo(tc)
			te, err := e.findThread(session, ref)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: err.Error()}, nil
			}
			te.mu.Lock()
			cancel := te.cancel
			done := te.done
			meta := te.meta
			te.mu.Unlock()
			if cancel == nil {
				return tn.ToolResult{Output: fmt.Sprintf("Thread %s (%s) is not running (status=%s).", meta.ID, meta.Name, meta.Status)}, nil
			}
			cancel()
			if done != nil {
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
			}
			note := ""
			if n := e.mail(meta.Session).waiting(meta.ID); n > 0 {
				note = fmt.Sprintf(" %d unread message(s) wait for its next turn; thread_send starts it.", n)
			}
			return tn.ToolResult{Output: fmt.Sprintf("Interrupted thread %s (%s); history preserved.%s", meta.ID, meta.Name, note)}, nil
		},
	}
}

func (e *Toolnexus) threadArchiveTool() tn.Tool {
	return tn.Tool{
		Name:        "thread_archive",
		Description: "Archive a thread, stopping any active turn and releasing its client resources while preserving its transcript.",
		InputSchema: tn.JSONSchema{
			"type":     "object",
			"required": []string{"thread"},
			"properties": map[string]any{
				"thread": map[string]any{"type": "string", "description": "Thread id or name."},
			},
		},
		Hints: &tn.ToolHints{ReadOnly: true},
		Execute: func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
			ref, _ := args["thread"].(string)
			if strings.TrimSpace(ref) == "" {
				return tn.ToolResult{IsError: true, Output: "thread_archive requires thread"}, nil
			}
			_, session, _, _ := turnContextInfo(tc)
			te, err := e.findThread(session, ref)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: err.Error()}, nil
			}
			te.mu.Lock()
			cancel := te.cancel
			done := te.done
			te.meta.Status = ThreadStatusArchived
			te.meta.UpdatedAt = time.Now().UTC()
			meta := te.meta
			te.mu.Unlock()

			if cancel != nil {
				cancel()
			}
			if done != nil {
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
			}
			te.mu.Lock()
			te.closeRuntimeLocked()
			te.mu.Unlock()

			wtNote := ""
			if n := len(e.mail(meta.Session).drop(meta.ID)); n > 0 {
				wtNote = fmt.Sprintf(" Dropped %d unread message(s).", n)
			}
			if meta.Worktree != "" {
				w := &worktree.Worktree{
					Name:   meta.Name,
					Branch: meta.Branch,
					Path:   meta.Worktree,
					Repo:   meta.WorktreeRepo,
					Base:   meta.WorktreeBase,
					Hook:   meta.WorktreeHook,
				}
				ch, cerr := w.Check(context.Background())
				if cerr == nil && !ch.Lost() {
					if rerr := w.Remove(context.Background(), false); rerr == nil {
						wtNote += fmt.Sprintf(" Removed unchanged worktree %s (branch %s).", meta.Worktree, meta.Branch)
					} else {
						wtNote += fmt.Sprintf(" Kept worktree %s (branch %s): %v.", meta.Worktree, meta.Branch, rerr)
					}
				} else {
					wtNote += fmt.Sprintf(" Kept dirty/ahead worktree at %s (branch %s).", meta.Worktree, meta.Branch)
				}
			}
			e.saveThreadManifest(session)

			return tn.ToolResult{Output: fmt.Sprintf("Archived thread %s (%s); transcript preserved.%s", meta.ID, meta.Name, wtNote)}, nil
		},
	}
}

// queryThreads answers the "threads" server query, listing active/idle/archived
// threads for session.
func queryThreads(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	includeArchived := !strings.EqualFold(strings.TrimSpace(arg), "active")
	return e.formatThreadList(session, includeArchived), nil
}
