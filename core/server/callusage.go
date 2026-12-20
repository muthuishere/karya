package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
)

// The context a session's newest request filled. Toolnexus reports one usage
// per turn, summed over every model call in it (a turn with five tool round
// trips adds five prompts together), so the status bar cannot use it. The
// per-call numbers are read here, from each model response as it streams
// through to toolnexus, and only from what the provider reported.

// contextOf is the prompt size one call's usage object reports, by its
// shape: OpenAI's prompt_tokens already includes cached tokens; Anthropic's
// input_tokens excludes cache reads and writes, so they are added. 0 = not
// reported.
func contextOf(u map[string]any) int {
	n := func(k string) (int, bool) { f, ok := u[k].(float64); return int(f), ok }
	if p, ok := n("prompt_tokens"); ok {
		return p
	}
	in, ok := n("input_tokens")
	if !ok {
		return 0
	}
	r, _ := n("cache_read_input_tokens")
	w, _ := n("cache_creation_input_tokens")
	return in + r + w
}

// usageObj is the usage object in one streamed JSON event, if any: top
// level (OpenAI chunks, Anthropic message_delta, a plain JSON response) or
// under message (Anthropic message_start).
func usageObj(j map[string]any) map[string]any {
	if u, ok := j["usage"].(map[string]any); ok {
		return u
	}
	if m, ok := j["message"].(map[string]any); ok {
		if u, ok := m["usage"].(map[string]any); ok {
			return u
		}
	}
	return nil
}

// LastContext is the context session's newest model call sent, as the
// provider reported it; 0 = unknown (no report, or an agent that keeps its
// own context).
func (e *Toolnexus) LastContext(session string) int {
	if v, ok := e.lastCtx.Load(session); ok {
		return v.(int)
	}
	return 0
}

// usageTee is the session client's HTTP transport: responses pass through
// unchanged while their usage is read.
type usageTee struct {
	base    http.RoundTripper
	e       *Toolnexus
	session string
}

func (t usageTee) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, err // a failed attempt is retried or ends the turn: not a report
	}
	t.e.lastCtx.Delete(t.session) // a new call: the last one's number no longer describes the context
	resp.Body = &usageBody{
		rc:  resp.Body,
		set: func(n int) { t.e.lastCtx.Store(t.session, n) },
		onDone: func(u map[string]any) {
			recordCallUsage(t.e, t.session, roleMain, u, true)
			t.e.addTurnUsage(t.session, u)
		},
	}
	return resp, nil
}

// maxLine bounds the partial line kept while scanning; a longer line (a
// huge non-usage event) is skipped, never buffered whole.
const maxLine = 1 << 20

// usageBody scans a response body line by line as it is read. Each usage
// object found is merged field by field (the newest value wins: Anthropic
// splits a call's usage over message_start and message_delta, and repeats
// cumulative fields), and the merged context is reported.
type usageBody struct {
	rc       io.ReadCloser
	set      func(int)
	onDone   func(map[string]any)
	doneOnce sync.Once
	line     []byte
	skip     bool // dropping an over-long line until its end
	u        map[string]any
}

func (b *usageBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.scan(p[:n])
	if err == io.EOF {
		b.finish()
	}
	return n, err
}

func (b *usageBody) Close() error {
	b.finish()
	return b.rc.Close()
}

func (b *usageBody) finish() {
	b.doneOnce.Do(func() {
		b.flush()
		if b.onDone != nil && len(b.u) > 0 {
			b.onDone(b.u)
		}
	})
}

func (b *usageBody) scan(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if !b.skip {
				b.line = append(b.line, p...)
				if len(b.line) > maxLine {
					b.line, b.skip = b.line[:0], true
				}
			}
			return
		}
		if !b.skip {
			b.line = append(b.line, p[:i]...)
			b.parse(b.line)
		}
		b.line, b.skip = b.line[:0], false
		p = p[i+1:]
	}
}

// flush parses a last line with no newline (a one-line JSON response).
func (b *usageBody) flush() {
	if len(b.line) > 0 && !b.skip {
		b.parse(b.line)
	}
	b.line = b.line[:0]
}

func (b *usageBody) parse(line []byte) {
	line = bytes.TrimSpace(line)
	line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
	if len(line) == 0 || line[0] != '{' || !bytes.Contains(line, []byte(`"usage"`)) {
		return
	}
	var j map[string]any
	if json.Unmarshal(line, &j) != nil {
		return
	}
	u := usageObj(j)
	if u == nil {
		return
	}
	if b.u == nil {
		b.u = map[string]any{}
	}
	for k, v := range u {
		if v != nil {
			b.u[k] = v
		}
	}
	if n := contextOf(b.u); n > 0 {
		b.set(n)
	}
}

// turnUsage sums one turn's model calls from each call's merged usage, the
// numbers the ledger records. ToolNexus's own turn usage adds Anthropic's
// message_start and message_delta usage together, and message_delta repeats
// the cumulative input and cache fields, so its input and cache come out
// doubled.
type turnUsage struct {
	mu sync.Mutex
	u  tn.Usage
}

// addTurnUsage adds one call's merged usage to session's turn, read by
// usageRecord as the ledger reads it. Input keeps the frame's meaning per
// dialect: Anthropic's excludes the cache (the ledger's input), OpenAI's
// prompt_tokens include it.
func (e *Toolnexus) addTurnUsage(session string, u map[string]any) {
	rec := usageRecord(u)
	if rec == nil {
		return
	}
	in := rec.Prompt
	if _, anth := u["input_tokens"]; anth {
		in = max(rec.Prompt-rec.CacheRead-rec.CacheWrite, 0)
	}
	c := tn.Usage{PromptTokens: int(in), CompletionTokens: int(rec.Output), CacheReadTokens: int(rec.CacheRead), CacheWriteTokens: int(rec.CacheWrite)}
	c.TotalTokens = c.PromptTokens + c.CompletionTokens
	v, _ := e.turnUse.LoadOrStore(session, &turnUsage{})
	tu := v.(*turnUsage)
	tu.mu.Lock()
	tu.u.PromptTokens += c.PromptTokens
	tu.u.CompletionTokens += c.CompletionTokens
	tu.u.TotalTokens += c.TotalTokens
	tu.u.CacheReadTokens += c.CacheReadTokens
	tu.u.CacheWriteTokens += c.CacheWriteTokens
	tu.mu.Unlock()
}

// TurnUsage is session's current turn summed from its calls as the provider
// reported them; false when no call went through the tee (an exec or ACP
// agent), so the caller keeps ToolNexus's number.
func (e *Toolnexus) TurnUsage(session string) (tn.Usage, bool) {
	v, ok := e.turnUse.Load(session)
	if !ok {
		return tn.Usage{}, false
	}
	tu := v.(*turnUsage)
	tu.mu.Lock()
	defer tu.mu.Unlock()
	return tu.u, true
}

// tee wraps the default transport for session's client.
func (e *Toolnexus) tee(session string) *http.Client {
	return &http.Client{Transport: usageTee{base: http.DefaultTransport, e: e, session: session}}
}
