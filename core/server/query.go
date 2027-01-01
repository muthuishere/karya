package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/wire"
)

// Queries the server answers. Each renders plain text, so every client shows
// the same thing without knowing engine types.
var queries = map[string]func(s *Server, ctx context.Context, session, arg string) (string, error){
	"tools":          queryTools,
	"inventory":      queryInventory,
	"watches":        queryWatches,
	"agents":         queryAgents,
	"sessions":       querySessions,
	"karya-sessions": queryKaryaSessions,
	"import":         queryImport,
	"context":        queryContext,
	"model":          queryModel,
	"max-turns":      queryMaxTurns,
	"providers":      queryProviders,
	"personas":       queryPersonas,
	"models":         queryModels,
	"handover":       queryHandover,
	"memory":         queryMemory,
	"dream":          queryDream,
	"commands":       queryCommands,
	"extensions":     queryExtensions,
	"retry":          queryRetry,
	"rewind":         queryRewind,
	"export":         queryExport,
	"compact":        queryCompact,
	"usage":          queryUsage,
	"reload": func(s *Server, ctx context.Context, _, _ string) (string, error) {
		reloadPrices()
		e, ok := s.engineWait(ctx).(*Toolnexus)
		if !ok {
			return "", fmt.Errorf("engine not ready")
		}
		out, err := e.ReloadRegistry()
		if err == nil {
			e.fireEvent(ctx, hooks.ConfigChange, "", map[string]any{"source": "providers"})
		}
		return out, err
	},
}

// QueryNames lists the supported queries, sorted.
func QueryNames() []string {
	out := make([]string, 0, len(queries))
	for k := range queries {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// query answers one query frame on c only. It never starts or touches a turn.
func (s *Server) query(c *conn, f wire.Frame) {
	r := wire.Frame{V: wire.Version, Kind: wire.KindResult, Session: f.Session, ReplyTo: f.Seq, Query: f.Query}
	fn := queries[f.Query]
	if fn == nil {
		r.IsError, r.Output = true, fmt.Sprintf("unknown query %q (have: %s)", f.Query, strings.Join(QueryNames(), ", "))
		c.send(s, r)
		return
	}
	if (f.Query == "model" || f.Query == "harness" || f.Query == "max-turns" || f.Query == "think" || f.Query == "plan" || f.Query == "coordinator" || f.Query == "thread_op") && (strings.TrimSpace(f.Text) != "" || f.Query == "plan" || f.Query == "coordinator") && f.Session != "" && validID(f.Session) {
		// Pinning a model, harness, max-turns, think, plan/coordinator mode, or
		// thread_op to a session that has not run yet: make the id known so the
		// first submit with it resolves instead of "unknown session".
		s.sessionFor(f.Session)
	}
	before, done := c.planned, make(chan struct{})
	if f.Query == "plan" || f.Query == "coordinator" { // mode toggles take effect in the order they were sent
		c.planned = done
	}
	go func() { // agents dials other servers; keep the read loop free
		defer close(done)
		if (f.Query == "plan" || f.Query == "coordinator") && before != nil {
			<-before
		}
		limit := 5 * time.Second
		if f.Query == "models" || f.Query == "inventory" || f.Query == "model" || f.Query == "handover" || f.Query == "thread_op" { // waits for startup, then asks every provider or runs a foreground thread turn
			limit = 60 * time.Second
		}
		if f.Query == "dream" || f.Query == "compact" { // one model call over the whole memory store
			limit = 5 * time.Minute
		}
		if f.Query == "import" || f.Query == "karya-sessions" { // crossmem reads the other agent's whole store; the picker loads each session
			limit = 2 * time.Minute
		}
		ctx, cancel := context.WithTimeout(s.baseCtx, limit)
		defer cancel()
		out, err := fn(s, ctx, f.Session, strings.TrimSpace(f.Text))
		if err != nil {
			r.IsError, r.Output = true, err.Error()
		} else {
			r.Output = out
		}
		c.send(s, r)
	}()
}

// engineReady is the engine once SetEngine ran, else nil.
func (s *Server) engineReady() Engine {
	select {
	case <-s.ready:
		return s.engine
	default:
		return nil
	}
}

// engineWait is the engine once it has started (a picker opened right after
// launch waits instead of failing), or nil if ctx ends or 30 s pass first.
func (s *Server) engineWait(ctx context.Context) Engine {
	select {
	case <-s.ready:
		return s.engine
	case <-ctx.Done():
	case <-time.After(30 * time.Second):
	}
	return nil
}

// queryModel shows the session's model, or with an argument switches it.
func queryModel(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus) // asked at startup: wait for the engine, not "unknown"
	if !ok {
		if m, ok := s.engineReady().(interface{ Model() string }); ok && m.Model() != "" {
			return m.Model(), nil
		}
		return "", fmt.Errorf("model not known yet (engine starting)")
	}
	if arg == "" {
		return e.ModelFor(session), nil
	}
	return e.SetModel(session, arg)
}

// queryMaxTurns shows the session's max-turns limit, or with an argument sets
// (or resets) it for the next turn.
func queryMaxTurns(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", fmt.Errorf("engine not ready")
	}
	if arg == "" {
		return fmt.Sprintf("%d", e.maxTurnsFor(session)), nil
	}
	if arg == "reset" || arg == "default" {
		return e.SetMaxTurns(session, 0)
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("max-turns %q: want a positive integer or reset", arg)
	}
	return e.SetMaxTurns(session, n)
}

// queryProviders lists every provider: kind, readiness, where it points.
// Never a key value: only the reference.
func queryProviders(s *Server, _ context.Context, _, _ string) (string, error) {
	e, ok := s.engineReady().(*Toolnexus)
	if !ok || e.Registry() == nil {
		return "", fmt.Errorf("no provider config: the model comes from KARYA_* env vars (create ~/.karya/karya.json to use providers)")
	}
	r := e.Registry()
	var b strings.Builder
	fmt.Fprintf(&b, "default %s", e.Model())
	if len(r.Sources) > 0 {
		fmt.Fprintf(&b, "  (config: %s)", strings.Join(r.Sources, ", "))
	}
	for _, id := range r.IDs() {
		p := r.P[id]
		mark, why := "✓", ""
		if ok, w := r.Ready(p); !ok {
			mark, why = "✗", "  "+w
		}
		where := p.BaseURL
		if p.Kind == "acp" {
			where = "acp"
			if argv, err := r.Argv(p); err == nil {
				where = "acp: " + strings.Join(argv, " ")
			}
		} else if p.Key != "" && !p.NoKey {
			where += "  key " + p.Key
		}
		fmt.Fprintf(&b, "\n%s %-12s %s%s", mark, id, where, why)
	}
	return b.String(), nil
}

// queryModels lists one provider's models ("" = the session's provider);
// "refresh" as a second word skips the cache.
func queryModels(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok || e.Registry() == nil {
		return "", fmt.Errorf("no provider config (create ~/.karya/karya.json)")
	}
	f := strings.Fields(arg)
	refresh := len(f) > 0 && f[len(f)-1] == "refresh"
	if refresh {
		f = f[:len(f)-1]
	}
	r := e.Registry()
	home, _ := os.UserHomeDir()
	cache := filepath.Join(home, ".karya", "cache")
	cur := e.ModelFor(session)
	ids := r.Ordered()
	if len(f) > 0 {
		if r.P[f[0]] == nil {
			return "", fmt.Errorf("unknown provider %q (have: %s)", f[0], strings.Join(ids, ", "))
		}
		ids = []string{f[0]}
	} else {
		ids = localFirst(r, ids)
	}
	// Ask every ready provider at once; agents take a few seconds to start.
	type listing struct {
		ms  []providers.Listed
		err error
	}
	got := make([]listing, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		p := r.P[id]
		if ok, why := r.Ready(p); !ok {
			got[i].err = errors.New(why)
			continue
		}
		wg.Add(1)
		go func(i int, p *providers.Provider) {
			defer wg.Done()
			got[i].ms, got[i].err = r.Models(ctx, p, keyValue, cache, refresh)
		}(i, p)
	}
	wg.Wait()
	var b strings.Builder
	fmt.Fprintf(&b, "current %s  (/model <provider>/<id> to switch, /models <provider> refresh to re-ask)", cur)
	for i, id := range ids {
		p, l := r.P[id], got[i]
		if len(l.ms) == 0 {
			if len(f) > 0 && l.err != nil {
				return "", l.err
			}
			if len(f) == 0 {
				continue // not available on this machine
			}
		}
		name := p.Name
		if name == "" {
			name = id
		}
		fmt.Fprintf(&b, "\n\n%s  (%s, %d models)", name, id, len(l.ms))
		for _, m := range l.ms {
			mark := "  "
			if id+"/"+m.ID == cur {
				mark = "▶ "
			}
			def := ""
			if m.ID == p.Default {
				def = "  (default)"
			}
			name := ""
			if m.Name != "" {
				name = "  [" + strings.Join(strings.Fields(strings.NewReplacer("[", "(", "]", ")").Replace(m.Name)), " ") + "]"
			}
			ctxs := ""
			if m.Context > 0 {
				ctxs = fmt.Sprintf("  %dk", m.Context/1000)
			}
			fmt.Fprintf(&b, "\n%s%s/%s%s%s%s", mark, id, m.ID, name, ctxs, def)
		}
		if l.err != nil {
			fmt.Fprintf(&b, "\n  (live list failed, showing configured models: %v)", l.err)
		}
	}
	return b.String(), nil
}

func queryTools(s *Server, ctx context.Context, session, _ string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", fmt.Errorf("engine not ready")
	}
	plan := e.ToolPlan(session)
	if plan == nil { // no turn yet: everything registered, tiers unknown
		plan = map[string]tn.ToolTier{}
		for _, t := range e.Toolkit().Tools() {
			plan[t.Name] = ""
		}
	}
	by := map[tn.ToolTier][]string{}
	for name, tier := range plan {
		by[tier] = append(by[tier], name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d tools", len(plan))
	for _, tier := range []tn.ToolTier{tn.TierCore, tn.TierListed, tn.TierDeferred, ""} {
		names := by[tier]
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		label := string(tier)
		if label == "" {
			label = "registered (tiers set on the first turn)"
		}
		fmt.Fprintf(&b, "\n%s (%d): %s", label, len(names), strings.Join(names, ", "))
	}
	if st := e.MCPStatus(); len(st) > 0 {
		keys := make([]string, 0, len(st))
		for k := range st {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\nmcp:")
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%v", k, st[k])
		}
	}
	return b.String(), nil
}

func queryWatches(s *Server, _ context.Context, session, _ string) (string, error) {
	ws := s.Watches(session)
	if len(ws) == 0 {
		return "no watches", nil
	}
	var b strings.Builder
	for i, w := range ws {
		if i > 0 {
			b.WriteByte('\n')
		}
		target := w.Target
		if w.Kind == "every" {
			target = w.Every.String()
		}
		fmt.Fprintf(&b, "%s  %s %s  fired %d", w.ID, w.Kind, target, w.Fired)
		if w.SendTo != "" {
			fmt.Fprintf(&b, "  → %s", w.SendTo)
		}
	}
	return b.String(), nil
}

func queryAgents(s *Server, ctx context.Context, session, _ string) (string, error) {
	as, err := (&Host{S: s, Session: session}).Agents(ctx)
	if err != nil {
		return "", err
	}
	if len(as) == 0 {
		return "no agents", nil
	}
	var b strings.Builder
	for i, a := range as {
		if i > 0 {
			b.WriteByte('\n')
		}
		state := "down"
		if a.Alive {
			state = "up"
		}
		self := ""
		if a.Self {
			self = " (this)"
		}
		fmt.Fprintf(&b, "%s%s  %s pid %d", a.Folder, self, state, a.PID)
		if len(a.Sessions) > 0 {
			fmt.Fprintf(&b, "  sessions %s", strings.Join(a.Sessions, " "))
		}
	}
	return b.String(), nil
}

func querySessions(s *Server, _ context.Context, session, _ string) (string, error) {
	if s.Sessions == nil {
		return "no sessions", nil
	}
	ids, err := s.Sessions.IDs()
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "no sessions", nil
	}
	if len(ids) > 20 {
		ids = ids[:20]
	}
	for i, id := range ids {
		if id == session {
			ids[i] = id + " (current)"
		}
	}
	return strings.Join(ids, "\n"), nil
}

func queryContext(s *Server, _ context.Context, session, _ string) (string, error) {
	var b strings.Builder
	window := s.contextWindow(session)
	var u *wire.Usage
	if ss := s.lookup(session); session != "" && ss != nil {
		ss.mu.Lock()
		if ss.usage != nil {
			c := *ss.usage
			u = &c
		}
		ss.mu.Unlock()
	}
	if u == nil {
		b.WriteString("no usage reported yet in this session")
	} else {
		fmt.Fprintf(&b, "last turn: %d input (%d cache read, %d cache write), %d output", u.InputTokens, u.CacheRead, u.CacheWrite, u.OutputTokens)
		switch used := u.ContextTokens; {
		case used > 0 && window > 0:
			fmt.Fprintf(&b, "\ncontext: %d / %d tokens (%.0f%%)", used, window, 100*float64(used)/float64(window))
		case used > 0:
			fmt.Fprintf(&b, "\ncontext: %d tokens (window unknown)", used)
		default:
			b.WriteString("\ncontext: not reported by the provider")
		}
	}
	if window > 0 && u == nil {
		fmt.Fprintf(&b, "\nwindow: %d tokens", window)
	}
	if e, ok := s.engineReady().(*Toolnexus); ok {
		p, _ := e.ProviderFor(session)
		fmt.Fprintf(&b, "\nmodel: %s", p.label())
		if at := compactAt(p); at > 0 && len(p.ACP) == 0 {
			fmt.Fprintf(&b, "\ncompacts at: %d tokens", at)
		} else {
			b.WriteString("\ncompaction: off")
		}
		if plan := e.ToolPlan(session); plan != nil {
			n := map[tn.ToolTier]int{}
			for _, t := range plan {
				n[t]++
			}
			fmt.Fprintf(&b, "\ntools: %d core, %d listed, %d deferred", n[tn.TierCore], n[tn.TierListed], n[tn.TierDeferred])
		}
	}
	return b.String(), nil
}

// localFirst lists providers on this machine (ollama, lmstudio, any
// localhost baseURL) before remote ones, so a local model is not buried
// under hundreds of hosted ones. Display only: Ordered still picks the
// default model.
func localFirst(r *providers.Registry, ids []string) []string {
	local := func(id string) bool {
		u := r.P[id].BaseURL
		return strings.Contains(u, "://localhost") || strings.Contains(u, "://127.0.0.1") || strings.Contains(u, "://[::1]")
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if local(id) {
			out = append(out, id)
		}
	}
	for _, id := range ids {
		if !local(id) {
			out = append(out, id)
		}
	}
	return out
}
