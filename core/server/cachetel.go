package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Cache-effectiveness telemetry: every model request a session makes (main
// loop, sub-agents, summary calls) is metered on the wire, because the
// streamed usage toolnexus reports is one total per turn. Each request
// records its prompt size, cache read and cache write; the session keeps
// totals, the recent requests, plan changes and anomaly warnings. karyad
// logs one line per request and every warning; clients read it all with
// the "cache" query (text, or "cache json").
//
// Anomaly rules, on a provider that reports its cache use (adapter Reports):
//   - prefix_miss: a request read nothing from the cache although the one
//     before it in the same loop used the cache, the prefix (tools and
//     system prompt) did not change, it came within the cache lifetime, and
//     the prompt is above the provider's minimum cacheable size;
//   - low_ratio: from the 4th turn, under half of the main loop's prompt
//     tokens (after each loop's cold first request) came from the cache.
//
// A change of the cached prefix (tools or system prompt) between two
// requests is logged as churn, and so is a new CachePlan for the session
// (model switch, client rebuild), each with the turn number, so a cache
// creation spike can be traced to its cause.

const (
	roleMain     = "main"
	roleChild    = "child"
	roleThread   = "thread"
	roleObserver = "observer" // an agent that watches a thread
	roleSummary  = "summary"
	roleHook     = "hook"   // a prompt hook's one-shot check
	roleDream    = "dream"  // the memory dream pass
	roleWeb      = "web"    // web_fetch reading a page for its prompt
	roleHuddle   = "huddle" // a persona's turn or vote

	dreamSession = "(dream)" // the dream pass belongs to no session; its calls are listed under this name

	cacheRecent   = 64 // requests kept per session
	cacheWarnings = 32 // warnings kept per session
	cacheBodyMax  = 8 << 20
)

// CacheRecord is one model request's cache use.
type CacheRecord struct {
	At         time.Time `json:"at"`
	Role       string    `json:"role"`
	Model      string    `json:"model"`
	Adapter    string    `json:"adapter"`
	Turn       int       `json:"turn"`
	N          int       `json:"n"`      // request number within its loop
	Prompt     int64     `json:"prompt"` // all prompt tokens, cached ones included
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
	Output     int64     `json:"output"`
	Ratio      float64   `json:"ratio"`
	Churn      []string  `json:"churn,omitempty"` // prefix parts that changed since the loop's last request
	Anomaly    string    `json:"anomaly,omitempty"`
}

// CacheTotals sums a set of requests.
type CacheTotals struct {
	Requests   int     `json:"requests"`
	Prompt     int64   `json:"prompt"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Output     int64   `json:"output"`
	Ratio      float64 `json:"ratio"`      // cache_read / prompt
	WarmRatio  float64 `json:"warm_ratio"` // the same without each loop's first request
	warmPrompt int64
	warmRead   int64
	warmN      int64
}

func (t *CacheTotals) add(r CacheRecord) {
	t.Requests++
	t.Prompt += r.Prompt
	t.CacheRead += r.CacheRead
	t.CacheWrite += r.CacheWrite
	t.Output += r.Output
	if r.N > 1 {
		t.warmPrompt += r.Prompt
		t.warmRead += r.CacheRead
		t.warmN++
	}
	t.Ratio = ratio(t.CacheRead, t.Prompt)
	t.WarmRatio = ratio(t.warmRead, t.warmPrompt)
}

func ratio(a, b int64) float64 {
	if b <= 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// CacheStats is one session's cache telemetry.
type CacheStats struct {
	Session  string        `json:"session"`
	Turns    int           `json:"turns"`
	Plan     *CachePlan    `json:"plan,omitempty"`
	Main     CacheTotals   `json:"main"`
	Children CacheTotals   `json:"children"`
	Other    CacheTotals   `json:"other"` // one-shot calls: summaries, prompt hooks, the dream pass
	Recent   []CacheRecord `json:"recent"`
	Warnings []string      `json:"warnings,omitempty"`

	ratioWarned bool
}

// cacheTelemetry holds every session's stats. The zero value is ready.
type cacheTelemetry struct {
	mu       sync.Mutex
	sessions map[string]*CacheStats
	main     map[string]*cacheStream // the main loop's stream, kept across client rebuilds
}

func (ct *cacheTelemetry) statsLocked(session string) *CacheStats {
	if ct.sessions == nil {
		ct.sessions = map[string]*CacheStats{}
	}
	s := ct.sessions[session]
	if s == nil {
		s = &CacheStats{Session: session}
		ct.sessions[session] = s
	}
	return s
}

// beginTurn counts a main-session turn.
func (ct *cacheTelemetry) beginTurn(session string) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.statsLocked(session).Turns++
}

func (ct *cacheTelemetry) warnLocked(s *CacheStats, msg string) {
	s.Warnings = append(s.Warnings, msg)
	if len(s.Warnings) > cacheWarnings {
		s.Warnings = s.Warnings[len(s.Warnings)-cacheWarnings:]
	}
	log.Printf("karyad: cache warning: session %s: %s", s.Session, msg)
}

// setPlan installs session's plan, logging a change with the turn number.
func (ct *cacheTelemetry) setPlan(session string, p *CachePlan) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	s := ct.statsLocked(session)
	switch {
	case s.Plan == nil:
		log.Printf("karyad: cache: session %s: %s", session, p)
	case s.Plan.Hash != p.Hash:
		log.Printf("karyad: cache: session %s: plan changed at turn %d (%s -> %s): %s; expect a cache write on the next request", session, s.Turns, s.Plan.Hash, p.Hash, p)
	}
	s.Plan = p
}

// mainStream is session's main loop stream, created once and re-pointed at
// the current adapter and plan when the client is rebuilt.
func (ct *cacheTelemetry) mainStream(session, model string, ad CacheAdapter, plan *CachePlan) *cacheStream {
	ct.setPlan(session, plan)
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.main == nil {
		ct.main = map[string]*cacheStream{}
	}
	cs := ct.main[session]
	if cs == nil {
		cs = &cacheStream{tel: ct, session: session, role: roleMain}
		ct.main[session] = cs
	}
	cs.mu.Lock()
	if cs.model != "" && (cs.model != model || cs.ad == nil || cs.ad.Name() != ad.Name()) {
		// Another model's cache holds nothing for this one: start the
		// baseline over, so the cold first request is not a miss.
		log.Printf("karyad: cache: session %s: model switched at turn %d (%s -> %s); the prompt cache starts cold", session, ct.sessions[session].Turns, cs.model, model)
		cs.last, cs.lastTools, cs.lastSystem, cs.churnLogged = nil, "", "", ""
		cs.n = 0 // the new model's first request is its loop's cold one, not a warm one
	}
	cs.model, cs.ad, cs.plan = model, ad, plan
	cs.mu.Unlock()
	return cs
}

// newStream is a fresh loop (one sub-agent run, one summary call).
func (ct *cacheTelemetry) newStream(session, role, model string, ad CacheAdapter, plan *CachePlan) *cacheStream {
	return &cacheStream{tel: ct, session: session, role: role, model: model, ad: ad, plan: plan}
}

// Stats is a copy of session's stats; nil when it has made no request.
func (ct *cacheTelemetry) Stats(session string) *CacheStats {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	s := ct.sessions[session]
	if s == nil {
		return nil
	}
	c := *s
	c.Recent = append([]CacheRecord(nil), s.Recent...)
	c.Warnings = append([]string(nil), s.Warnings...)
	return &c
}

func (ct *cacheTelemetry) sessionIDs() []string {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	out := make([]string, 0, len(ct.sessions))
	for id := range ct.sessions {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// cacheStream is one loop of requests that share a prefix: a session's main
// loop, one sub-agent run, or a one-shot call.
type cacheStream struct {
	tel           *cacheTelemetry
	session, role string

	mu          sync.Mutex
	model       string
	ad          CacheAdapter
	plan        *CachePlan
	n           int
	pendTools   string // prefix fingerprint of the request in flight
	pendSystem  string
	lastTools   string // ... of the last recorded request
	lastSystem  string
	last        *CacheRecord
	lastAt      time.Time
	churnLogged string
}

// observe fingerprints the outgoing body's prefix (after marking).
func (cs *cacheStream) observe(body map[string]any) {
	tools, sys := prefixParts(body)
	cs.mu.Lock()
	cs.pendTools, cs.pendSystem = shortHash(tools), shortHash(sys)
	cs.mu.Unlock()
}

// ttl is how long the loop's cache entries live.
func (cs *cacheStream) ttl() time.Duration {
	if cs.plan != nil {
		// Only a marked segment lives as long as its TTL says: an adapter
		// that places no breakpoints gets the provider's short lifetime.
		if s := cs.plan.Segment(segTranscript); s != nil && s.Breakpoint && s.TTL == "1h" {
			return time.Hour
		}
	}
	return 5 * time.Minute
}

// record books one response's usage and applies the anomaly rules.
func (cs *cacheStream) record(u map[string]any) {
	r := usageRecord(u)
	if r == nil {
		return
	}
	now := time.Now()
	cs.mu.Lock()
	cs.n++
	r.At, r.Role, r.Model, r.N = now, cs.role, cs.model, cs.n
	ad := cs.ad
	if ad == nil {
		ad = noneAdapter{}
	}
	ttl := cs.ttl()
	r.Adapter = ad.Name()
	if cs.last != nil {
		if cs.pendTools != cs.lastTools {
			r.Churn = append(r.Churn, "tools")
		}
		if cs.pendSystem != cs.lastSystem {
			r.Churn = append(r.Churn, "system")
		}
		if ad.Reports() && len(r.Churn) == 0 && r.CacheRead == 0 && cs.last.CacheRead+cs.last.CacheWrite > 0 &&
			now.Sub(cs.lastAt) < ttl && r.Prompt >= int64(ad.MinPrefix()) {
			r.Anomaly = "prefix_miss"
		}
	}
	cs.last, cs.lastAt = r, now
	cs.lastTools, cs.lastSystem = cs.pendTools, cs.pendSystem
	churnNote := ""
	if len(r.Churn) > 0 && strings.Join(r.Churn, ",") != cs.churnLogged {
		churnNote = strings.Join(r.Churn, ", ")
	}
	cs.churnLogged = strings.Join(r.Churn, ",")
	cs.mu.Unlock()

	ct := cs.tel
	ct.mu.Lock()
	defer ct.mu.Unlock()
	s := ct.statsLocked(cs.session)
	r.Turn = s.Turns
	switch cs.role {
	case roleMain:
		s.Main.add(*r)
	case roleChild, roleThread, roleObserver:
		s.Children.add(*r)
	default:
		s.Other.add(*r)
	}
	s.Recent = append(s.Recent, *r)
	if len(s.Recent) > cacheRecent {
		s.Recent = s.Recent[len(s.Recent)-cacheRecent:]
	}
	log.Printf("karyad: cache: session %s %s#%d turn %d [%s]: prompt %d, read %d (%.0f%%), write %d, out %d",
		cs.session, cs.role, r.N, r.Turn, r.Adapter, r.Prompt, r.CacheRead, 100*r.Ratio, r.CacheWrite, r.Output)
	if churnNote != "" {
		log.Printf("karyad: cache: session %s %s#%d turn %d: cached prefix changed (%s); this request writes it again", cs.session, cs.role, r.N, r.Turn, churnNote)
	}
	if r.Anomaly != "" {
		ct.warnLocked(s, fmt.Sprintf("%s request %d (turn %d) read 0 of %d prompt tokens from the cache although the prefix was unchanged and cached within its %v lifetime: check breakpoint placement or provider support",
			cs.role, r.N, r.Turn, r.Prompt, ttl))
	}
	// Gated on the warm requests' average size: prompts below the provider's
	// minimum cacheable size are never cached, however many add up.
	if cs.role == roleMain && ad.Reports() && s.Turns > 3 && s.Main.warmN > 0 && s.Main.warmPrompt >= int64(ad.MinPrefix())*s.Main.warmN {
		low := s.Main.WarmRatio < 0.5
		if low && !s.ratioWarned {
			ct.warnLocked(s, fmt.Sprintf("cache is not hitting: %.0f%% of the main loop's prompt tokens came from the cache after turn %d (want 50%% or more); check breakpoint placement or provider support",
				100*s.Main.WarmRatio, s.Turns-1))
		}
		s.ratioWarned = low
	}
}

// usageRecord reads a provider usage object (merged over a stream) into a
// record; nil when it carries no token counts. Anthropic's input_tokens
// excludes the cached part; OpenAI's prompt_tokens includes it.
func usageRecord(u map[string]any) *CacheRecord {
	if len(u) == 0 {
		return nil
	}
	n := func(m map[string]any, k string) int64 {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case json.Number:
			i, _ := v.Int64()
			return i
		}
		return 0
	}
	r := &CacheRecord{}
	d, _ := u["prompt_tokens_details"].(map[string]any)
	if _, anth := u["input_tokens"]; anth {
		r.CacheRead = n(u, "cache_read_input_tokens")
		r.CacheWrite = n(u, "cache_creation_input_tokens")
		r.Prompt = n(u, "input_tokens") + r.CacheRead + r.CacheWrite
		r.Output = n(u, "output_tokens")
	} else {
		r.Prompt = n(u, "prompt_tokens")
		r.Output = n(u, "completion_tokens")
		if d != nil {
			r.CacheRead = n(d, "cached_tokens")
			r.CacheWrite = n(d, "cache_write_tokens") // OpenRouter
		}
		if r.CacheRead == 0 {
			r.CacheRead = n(u, "prompt_cache_hit_tokens") // DeepSeek
		}
	}
	if r.Prompt+r.Output == 0 {
		return nil
	}
	r.Ratio = ratio(r.CacheRead, r.Prompt)
	return r
}

// ---- the wire ----

// cacheRT meters every response of a stream and, for a sub-agent, marks the
// request body from the plan and adds the provider's extra headers (the
// agents runtime passes neither PromptCache nor Headers to its client).
type cacheRT struct {
	base    http.RoundTripper
	stream  *cacheStream
	mark    func(map[string]any) // nil = body untouched
	headers map[string]string
	// book writes one call to the usage ledger; wire is the model its request
	// named, u the usage the provider reported (nil = none) and ok whether the
	// call completed. It is the client's, not the stream's: a command that names
	// a model has its own client on the session's stream.
	book func(wire string, u map[string]any, ok bool)
	// refused is told of a request the provider refused for its content; nil = nobody.
	refused func(wire string, r *http.Request)
}

func (t *cacheRT) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if len(t.headers) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			if r.Header.Get(k) == "" {
				r.Header.Set(k, v)
			}
		}
	}
	if t.mark != nil && r.Body != nil && r.Method == http.MethodPost {
		var err error
		if r, err = t.rewrite(r); err != nil {
			return nil, err
		}
	}
	wire := ""
	if t.stream != nil {
		wire = wireModel(r)
	}
	resp, err := base.RoundTrip(r)
	if err == nil && resp != nil && t.refused != nil && contentRefused(resp.StatusCode) {
		t.refused(wire, r)
	}
	// A call with no response or a refusal is a failed one. Each retry and
	// fallback attempt is a request of its own, so each is booked once.
	if t.book != nil && r.Method == http.MethodPost && (err != nil || resp.StatusCode < 200 || resp.StatusCode > 299) {
		t.book(wire, nil, false)
	}
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK || resp.Body == nil || t.stream == nil {
		return resp, err
	}
	resp.Body = &usageReader{rc: resp.Body, ctx: r.Context(), sse: strings.Contains(resp.Header.Get("Content-Type"), "event-stream"), done: func(u map[string]any, ok bool) {
		t.stream.record(u)
		if t.book != nil {
			t.book(wire, u, ok)
		}
	}}
	return resp, nil
}

// wireModel is the model a request's body names: the one that is paid, which
// a fallback or a hook may have changed since the client was made.
func wireModel(r *http.Request) string {
	if r.GetBody == nil {
		return ""
	}
	b, err := r.GetBody()
	if err != nil {
		return ""
	}
	defer b.Close()
	dec := json.NewDecoder(b)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		if key == "model" {
			var m string
			if dec.Decode(&m) != nil {
				return ""
			}
			return m
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}

func (t *cacheRT) rewrite(r *http.Request) (*http.Request, error) {
	raw, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	out := raw
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers go back out exactly as they came in
	var body map[string]any
	if dec.Decode(&body) == nil && body != nil {
		if _, isLLM := body["messages"]; isLLM {
			t.mark(body)
			if t.stream != nil {
				t.stream.observe(body)
			}
			if b, err := json.Marshal(body); err == nil {
				out = b
			}
		}
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(out))
	r2.ContentLength = int64(len(out))
	r2.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(out)), nil }
	return r2, nil
}

// usageReader passes a response through untouched while it collects the
// usage object: from every SSE event that carries one (later values win,
// so cumulative counts are never added twice), or from a JSON body. It
// reports once, at EOF, a read error or Close.
//
// The call failed when the response carried an error, or broke (a read error,
// or the request cancelled) before its end marker. Closing early is not a
// failure: ToolNexus stops reading at [DONE].
type usageReader struct {
	rc     io.ReadCloser
	ctx    context.Context // the request's; nil = never cancelled
	sse    bool
	broken bool // a read failed
	ended  bool // the answer's end marker was seen
	failed bool // the provider sent an error
	carry  []byte
	buf    []byte
	usage  map[string]any
	once   sync.Once
	done   func(u map[string]any, ok bool)
	tooBig bool
}

func (u *usageReader) Read(p []byte) (int, error) {
	n, err := u.rc.Read(p)
	if n > 0 {
		u.feed(p[:n])
	}
	if err != nil {
		u.broken = u.broken || err != io.EOF
		u.finish()
	}
	return n, err
}

func (u *usageReader) Close() error {
	u.finish()
	return u.rc.Close()
}

func (u *usageReader) feed(b []byte) {
	if !u.sse {
		if len(u.buf)+len(b) > cacheBodyMax {
			u.tooBig, u.buf = true, nil
		}
		if !u.tooBig {
			u.buf = append(u.buf, b...)
		}
		return
	}
	u.carry = append(u.carry, b...)
	for {
		i := bytes.IndexByte(u.carry, '\n')
		if i < 0 {
			if len(u.carry) > cacheBodyMax { // a runaway line: give up on it
				u.carry = nil
			}
			return
		}
		u.line(u.carry[:i])
		u.carry = u.carry[i+1:]
	}
}

func (u *usageReader) line(l []byte) {
	l = bytes.TrimSpace(l)
	if !bytes.HasPrefix(l, []byte("data:")) {
		return
	}
	data := bytes.TrimSpace(l[5:])
	if string(data) == "[DONE]" {
		u.ended = true
		return
	}
	// Parse only the events that can matter; most are text deltas.
	if !bytes.Contains(data, []byte(`"usage"`)) && !bytes.Contains(data, []byte(`"error"`)) &&
		!bytes.Contains(data, []byte(`_reason"`)) && !bytes.Contains(data, []byte(`"message_stop"`)) {
		return
	}
	var j map[string]any
	if json.Unmarshal(data, &j) != nil {
		return
	}
	u.note(j)
	u.merge(j)
}

// note reads how the answer ended from one event or body.
func (u *usageReader) note(j map[string]any) {
	switch {
	case j["error"] != nil || j["type"] == "error":
		u.failed = true
	case j["type"] == "message_stop":
		u.ended = true
	}
	if d, ok := j["delta"].(map[string]any); ok { // Anthropic message_delta
		if r, _ := d["stop_reason"].(string); r != "" {
			u.ended = true
		}
	}
	if c, _ := j["choices"].([]any); len(c) > 0 {
		m, _ := c[0].(map[string]any)
		if r, _ := m["finish_reason"].(string); r != "" {
			u.ended = true
			u.failed = u.failed || r == "error"
		}
	}
}

func (u *usageReader) merge(j map[string]any) {
	m, _ := j["usage"].(map[string]any)
	if m == nil {
		if msg, ok := j["message"].(map[string]any); ok { // Anthropic message_start
			m, _ = msg["usage"].(map[string]any)
		}
	}
	if m == nil {
		return
	}
	if u.usage == nil {
		u.usage = map[string]any{}
	}
	for k, v := range m {
		if v != nil {
			u.usage[k] = v
		}
	}
}

func (u *usageReader) finish() {
	u.once.Do(func() {
		if u.sse && len(u.carry) > 0 {
			u.line(u.carry)
		}
		if !u.sse && !u.tooBig && len(u.buf) > 0 {
			var j map[string]any
			if json.Unmarshal(u.buf, &j) == nil {
				u.ended = true
				u.note(j)
				u.merge(j)
			} else { // an event stream without its Content-Type: read it as one
				for _, l := range bytes.Split(u.buf, []byte("\n")) {
					u.line(l)
				}
			}
			u.buf = nil
		}
		ok := !u.failed && (u.ended || !u.broken && (u.ctx == nil || u.ctx.Err() == nil))
		if (u.usage != nil || !ok) && u.done != nil {
			u.done(u.usage, ok)
		}
	})
}

// ---- engine wiring ----

// sessionCache is the main client's cache wiring for session: the plan,
// the BodyTransform that applies it, and the metering HTTP client.
func (e *Toolnexus) sessionCache(session string, p Provider, sp *sessPrompt) (*CachePlan, func(map[string]any) map[string]any, *http.Client) {
	ad := adapterFor(p)
	plan := sessionPlan(ad, session, sp)
	cs := e.ctel.mainStream(session, p.label(), ad, plan)
	transform := func(body map[string]any) map[string]any {
		ad.Apply(body, plan)
		cs.observe(body)
		return body
	}
	return plan, transform, &http.Client{Transport: &cacheRT{stream: cs, book: e.booker(session, roleMain, p),
		refused: func(wire string, r *http.Request) { e.noteRefusal(session, wire, r) }}}
}

// childTransport is the transport of an agent that works for a session (role:
// child, thread or observer): the same adapter as its provider's main
// sessions, on the child's own plan, metered under session.
func (e *Toolnexus) childTransport(p Provider, session, role string) http.RoundTripper {
	ad := adapterFor(p)
	plan := childPlan(ad)
	t := &cacheRT{stream: e.ctel.newStream(session, role, p.label(), ad, plan), headers: p.Headers, book: e.booker(session, role, p)}
	if ad.Name() != adapterImplicit && ad.Name() != adapterNone {
		t.mark = func(b map[string]any) { ad.Apply(b, plan) }
	}
	if role == roleThread { // its turn repairs its history and logs why (repair.go)
		t.refused = func(wire string, r *http.Request) { e.noteRefusal(session, wire, r) }
	}
	return t
}

// oneShot is a metered client for one call on p under session (a summary, a
// hook's check). It is not marked: a single request would pay the cache write
// and never read it.
func (e *Toolnexus) oneShot(session, role string, p Provider) *http.Client {
	return &http.Client{Transport: &cacheRT{stream: e.ctel.newStream(session, role, p.label(), adapterFor(p), nil), book: e.booker(session, role, p)}}
}

// booker writes the calls of a client on p to the usage ledger. A thread's
// calls are also summed for the turn, for its budget and its report.
func (e *Toolnexus) booker(session, role string, p Provider) func(string, map[string]any, bool) {
	return func(wire string, u map[string]any, ok bool) {
		r := usageRecord(u)
		if r == nil && !ok {
			r = &CacheRecord{} // a failed call with nothing reported still leaves a row
		}
		if r != nil {
			e.recordCallUsage(session, role, p, wire, r, ok)
		}
		if role == roleThread {
			e.addTurnUsage(session, u)
		}
	}
}

// CacheStats is session's cache telemetry (nil before its first request).
func (e *Toolnexus) CacheStats(session string) *CacheStats { return e.ctel.Stats(session) }

// ---- the "cache" query ----

func init() {
	queries["cache"] = queryCache
}

// queryCache reports the session's cache use ("json" as the argument gives
// the raw stats). With no session it lists every session's totals.
func queryCache(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", fmt.Errorf("engine not ready")
	}
	asJSON := strings.EqualFold(strings.TrimSpace(arg), "json")
	if session == "" {
		var all []*CacheStats
		for _, id := range e.ctel.sessionIDs() {
			all = append(all, e.ctel.Stats(id))
		}
		if asJSON {
			b, err := json.MarshalIndent(all, "", "  ")
			return string(b), err
		}
		if len(all) == 0 {
			return "no model requests yet", nil
		}
		var b strings.Builder
		for _, st := range all {
			fmt.Fprintf(&b, "%s: %d turns, main %d req %.0f%% cached, children %d req %.0f%% cached, %d warnings\n",
				st.Session, st.Turns, st.Main.Requests, 100*st.Main.Ratio, st.Children.Requests, 100*st.Children.Ratio, len(st.Warnings))
		}
		return strings.TrimRight(b.String(), "\n"), nil
	}
	st := e.ctel.Stats(session)
	if asJSON {
		b, err := json.MarshalIndent(st, "", "  ")
		return string(b), err
	}
	return renderCacheStats(st), nil
}

func renderCacheStats(st *CacheStats) string {
	if st == nil {
		return "no model requests yet in this session"
	}
	var b strings.Builder
	if st.Plan != nil {
		fmt.Fprintf(&b, "%s\n", st.Plan)
	}
	line := func(name string, t CacheTotals) {
		if t.Requests == 0 {
			return
		}
		fmt.Fprintf(&b, "%s: %d requests, prompt %d, cache read %d (%.0f%%; %.0f%% after each loop's first request), cache write %d, output %d\n",
			name, t.Requests, t.Prompt, t.CacheRead, 100*t.Ratio, 100*t.WarmRatio, t.CacheWrite, t.Output)
	}
	fmt.Fprintf(&b, "turns: %d\n", st.Turns)
	line("main", st.Main)
	line("sub-agents", st.Children)
	line("one-shot calls (summaries, hooks, dream)", st.Other)
	if n := len(st.Recent); n > 0 {
		b.WriteString("recent requests:\n")
		for _, r := range st.Recent[max(0, n-10):] {
			fmt.Fprintf(&b, "  turn %d %s#%d: prompt %d, read %d (%.0f%%), write %d", r.Turn, r.Role, r.N, r.Prompt, r.CacheRead, 100*r.Ratio, r.CacheWrite)
			if len(r.Churn) > 0 {
				fmt.Fprintf(&b, ", prefix changed (%s)", strings.Join(r.Churn, ", "))
			}
			if r.Anomaly != "" {
				fmt.Fprintf(&b, ", %s", r.Anomaly)
			}
			b.WriteString("\n")
		}
	}
	for _, w := range st.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	return strings.TrimRight(b.String(), "\n")
}
