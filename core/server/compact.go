package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

// Compaction is one context compaction, reported to the server for the
// compacted frame. Token counts are what triggered it: provider usage for
// the history the provider has seen, plus an estimate for anything newer.
type Compaction struct {
	TokensBefore, TokensAfter int
	Summary                   string
}

// Compaction defaults until S8 measures real growth. Both are configurable
// (backend overlay or KARYA_CONTEXT_WINDOW / KARYA_COMPACT_FRACTION).
const (
	DefaultContextWindow   = 128_000
	DefaultCompactFraction = 0.8
	// CompactReserve is the headroom kept below the window when no fraction
	// is configured; the trigger is window - reserve, never below the fraction.
	CompactReserve = 13_000
)

// summarizerPrompt is Karya's own instruction for the summary call.
const summarizerPrompt = `You condense an agent's working history so the work can continue in a fresh context.
Write a dense summary that keeps: the user's goals and constraints, decisions made and why, files and commands touched with their outcome, errors seen and how they were resolved, and what remains to do next. Keep exact paths, identifiers and numbers. Do not invent anything. Stay under 1500 words: when there is more, drop the oldest detail first, never what remains to do. Output only the summary.`

// anchor is the last provider-reported context size for a session: the
// prompt+completion tokens of the call that saw the first n messages.
type anchor struct {
	tokens int
	n      int
}

// sessionAnchors remembers anchors across turns; a turn's client is new each
// time but the session's history is not.
type sessionAnchors struct {
	mu sync.Mutex
	m  map[string]anchor
}

func (a *sessionAnchors) get(id string) anchor {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.m[id]
}

func (a *sessionAnchors) set(id string, v anchor) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[string]anchor{}
	}
	a.m[id] = v
}

// countTokens uses the anchor when it still describes a prefix of msgs
// (no compaction since), estimating only the newer suffix; otherwise it
// estimates everything.
func countTokens(an anchor, msgs []any) int {
	if an.tokens > 0 && an.n > 0 && an.n <= len(msgs) {
		return an.tokens + agents.EstimateTokens(msgs[an.n:])
	}
	return agents.EstimateTokens(msgs)
}

// usageTotal reads prompt+completion tokens from a raw provider payload
// (OpenAI or Anthropic shape, cache tokens included). 0 = not reported.
func usageTotal(resp map[string]any) int {
	u, _ := resp["usage"].(map[string]any)
	if u == nil {
		return 0
	}
	n := 0
	for _, k := range []string{"prompt_tokens", "completion_tokens", "input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if v, ok := u[k].(float64); ok {
			n += int(v)
		}
	}
	return n
}

// compactHooks builds the turn's BeforeLLM/AfterLLM hooks. A failed summary
// never fails the turn: the old context goes out unchanged and nothing is
// reported.
func (e *Toolnexus) compactHooks(ctx context.Context, session string, p Provider, onCompact func(Compaction)) *tn.Hooks {
	at := compactAt(p)
	if at <= 0 || len(p.ACP) > 0 || len(p.Exec) > 0 { // an ACP agent keeps its own context
		return nil
	}
	var sent int // messages in the call about to be made
	var pending *Compaction
	count := func(msgs []any) int { return countTokens(e.anchors.get(session), msgs) }
	compact := agents.Compactor(agents.CompactorOptions{
		MaxTokens:   at,
		CountTokens: count,
		Summarize:   func(older []any) (string, error) { return e.summarizeHooked(ctx, session, p, older) },
		OnCompact: func(_ context.Context, ci agents.CompactInfo) {
			pending = &Compaction{TokensBefore: ci.TokensBefore, TokensAfter: ci.TokensAfter, Summary: ci.Summary}
		},
	})
	return &tn.Hooks{
		BeforeLLM: func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			pending = nil
			// A tool result too big for the request (saved before the cap, or
			// over a small window) is clipped first, so neither the request
			// nor the summary call carries it (toolcap.go).
			clipped := false
			if msgs, ok := clipHistory(ev.Messages, historyBudget(p)); ok {
				ev.Messages, clipped = msgs, true
				e.anchors.set(session, anchor{}) // it described the unclipped prefix
			}
			var ov *tn.LLMOverride
			if tokens := count(ev.Messages); e.compactDue(session, tokens, at) {
				var err error
				if ov, err = compact(ctx, ev); err != nil {
					if ctx.Err() != nil {
						return nil, err // cancelled: let the turn end
					}
					log.Printf("karyad: session %s: compaction failed, keeping full context: %v", session, err)
					e.compactLater(session, tokens, p)
					ov = nil
				}
			}
			if ov != nil && pending != nil {
				switch {
				case pending.TokensAfter >= pending.TokensBefore:
					ov = nil // not smaller: keep the full context
				default:
					// The engine saves only the context it ends with, so log the
					// full history first; the store keeps it when the compacted
					// list is saved later.
					if err := e.store.Save(session, ev.Messages); err != nil {
						log.Printf("karyad: compaction skipped, history not saved: %v", err)
						ov = nil
						break
					}
					e.anchors.set(session, anchor{}) // the prefix it described is gone
					if onCompact != nil {
						onCompact(*pending)
					}
					e.postCompact(ctx, session, p, *pending)
				}
			}
			if ov == nil && clipped {
				ov = &tn.LLMOverride{Messages: ev.Messages}
			}
			sent = len(ev.Messages)
			if ov != nil && ov.Messages != nil {
				sent = len(ov.Messages)
			}
			ov = scrubEmptyText(ev, ov)
			ov = systemToUser(p.Style, ev, ov)
			ov = e.guardHistory(session, p.Style, ev, ov)
			ov = e.inlineFor(session, p, ev, ov)
			return ov, nil
		},
		AfterLLM: func(_ context.Context, ev tn.AfterLLMEvent) error {
			if n := usageTotal(ev.Response); n > 0 {
				// The reply is the next message; its tokens are in n too.
				e.anchors.set(session, anchor{tokens: n, n: sent + 1})
			} else if n := e.LastContext(session); n > 0 {
				// A streamed call's usage is not in ev.Response; the wire meter
				// (callusage.go) read its prompt size. The reply is estimated.
				e.anchors.set(session, anchor{tokens: n, n: sent})
			}
			return nil
		},
	}
}

// compactDue reports whether a context of tokens is worth a compaction: over
// the limit at, and grown past the point an attempt that came to nothing set
// (compactLater). A context back under the limit clears that point.
func (e *Toolnexus) compactDue(session string, tokens, at int) bool {
	if tokens <= at {
		e.compactFrom.Delete(session)
		return false
	}
	from, ok := e.compactFrom.Load(session)
	return !ok || tokens >= from.(int)
}

// compactLater puts the next automatic compaction off until the context has
// grown by another twentieth of the window. Every attempt pays for a summary
// call, and one made again on the same context ends the same way. A context
// that reaches the window meanwhile is compacted by compactOverflow.
func (e *Toolnexus) compactLater(session string, tokens int, p Provider) {
	e.compactFrom.Store(session, tokens+max(p.planWindow()/20, 1))
}

// compactOverflow runs when the provider rejects a call as too long for its
// window (toolnexus CompactOnOverflow): it compacts to half the window,
// whatever the proactive threshold, and the same turn is re-sent. Returning
// nothing lets the overflow fail the turn as before.
//
// Tool results are clipped first, harder than before each call: the provider
// disagrees with Karya's estimate. Without that, one huge recent result
// could not be compacted away: it sat in the kept tail, or went to the
// summary call, which overflowed too, so no compaction was made at all.
func (e *Toolnexus) compactOverflow(ctx context.Context, session string, sc *sessClient, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
	p := sc.p
	clipped := false
	if msgs, ok := clipHistory(ev.Messages, max(2_000, historyBudget(p)/4)); ok {
		ev.Messages, clipped = msgs, true
		e.anchors.set(session, anchor{})
	}
	var done *Compaction
	compactor := func(maxTokens, keepTail int) func(context.Context, tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
		return agents.Compactor(agents.CompactorOptions{
			MaxTokens:   maxTokens,
			KeepTail:    keepTail,
			CountTokens: func(msgs []any) int { return countTokens(e.anchors.get(session), msgs) },
			Summarize:   func(older []any) (string, error) { return e.summarizeHooked(ctx, session, p, older) },
			OnCompact: func(_ context.Context, ci agents.CompactInfo) {
				done = &Compaction{TokensBefore: ci.TokensBefore, TokensAfter: ci.TokensAfter, Summary: ci.Summary}
			},
		})
	}
	ov, err := compactor(p.planWindow()/2, 0)(ctx, ev)
	if err == nil && ov == nil && clipped {
		// The clipped transcript may fit as it is, but toolnexus re-sends only
		// a strictly shorter one: fold the older part into a summary too.
		ov, err = compactor(1, p.planWindow()/4)(ctx, ev)
	}
	if err != nil || ov == nil || done == nil {
		if err != nil {
			log.Printf("karyad: overflow compaction failed: %v", err)
		}
		return nil, nil
	}
	if err := e.store.Save(session, ev.Messages); err != nil { // keep the full history, as proactive compaction does
		log.Printf("karyad: overflow compaction skipped, history not saved: %v", err)
		return nil, nil
	}
	e.anchors.set(session, anchor{})
	if ti, ok := ctx.Value(turnKey{}).(*turnInfo); ok && ti.h.OnCompact != nil {
		ti.h.OnCompact(*done)
	}
	e.postCompact(ctx, session, p, *done)
	return e.guardHistory(session, p.Style, ev, systemToUser(p.Style, ev, ov)), nil
}

// summarize asks the session's own provider for a summary, with no tools.
func (e *Toolnexus) summarize(ctx context.Context, session string, p Provider, older []any) (string, error) {
	return e.summarizeWith(ctx, session, p, summarizerPrompt, older)
}

// summarizeWith is summarize with its own instruction (compaction, handover).
// It asks for as much output as a turn on p does, and fails when the summary
// is cut off there or empty: the end of a summary is what remains to be done,
// and a history replaced by half of one cannot be got back by the model.
func (e *Toolnexus) summarizeWith(ctx context.Context, session string, p Provider, system string, older []any) (string, error) {
	b, err := json.Marshal(older)
	if err != nil {
		return "", err
	}
	params := p
	params.Thinking = "" // it would take its tokens from the summary's
	cut := false
	c := tn.CreateClient(tn.ClientOptions{
		BaseURL:       p.BaseURL,
		Style:         p.Style,
		Model:         p.Model,
		APIKeyEnv:     p.KeyEnv,
		APIKey:        p.apiKey(),
		Headers:       p.Headers,
		SystemPrompt:  system,
		MaxTurns:      1,
		BodyTransform: modelParams(params, nil),
		HTTPClient:    e.oneShot(session, roleSummary, p), // metered, not marked (cachetel.go)
		Hooks: &tn.Hooks{AfterLLM: func(_ context.Context, ev tn.AfterLLMEvent) error {
			cut = cutOff(ev.Response)
			return nil
		}},
	})
	res, err := c.Run(ctx, "Summarize this history:\n"+string(b), nil)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(res.Text)
	switch {
	case cut:
		return "", errors.New("the summary was cut off at the model's output limit, so it was not used (a larger maxOutput for this model allows a longer one)")
	case text == "":
		return "", errors.New("the model returned an empty summary, so it was not used")
	}
	return text, nil
}

// cutOff reports whether a raw model response (OpenAI chat or Anthropic
// messages shape) stopped at an output or context limit instead of ending.
func cutOff(r map[string]any) bool {
	if s, _ := r["stop_reason"].(string); s == "max_tokens" || s == "model_context_window_exceeded" {
		return true
	}
	cs, _ := r["choices"].([]any)
	if len(cs) == 0 {
		return false
	}
	c, _ := cs[0].(map[string]any)
	return c["finish_reason"] == "length"
}

// systemToUser rewrites role "system" messages in the call about to be made as
// user messages, for the anthropic dialect only. Toolnexus keeps the system
// prompt out of an anthropic transcript (it goes in the top-level "system"),
// but its compactor writes the summary as a system message, which then lands
// in messages[0] and Anthropic rejects: "use the top-level 'system'
// parameter". The summary is stored that way, so this runs on every call, not
// only the one that compacted. Consecutive user turns are merged by the API.
func systemToUser(style tn.ClientStyle, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	if style != tn.StyleAnthropic {
		return ov
	}
	msgs := ev.Messages
	if ov != nil && ov.Messages != nil {
		msgs = ov.Messages
	}
	var out []any
	for i, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok || mm["role"] != "system" {
			continue
		}
		if out == nil {
			out = append([]any(nil), msgs...)
		}
		cp := make(map[string]any, len(mm))
		for k, v := range mm {
			cp[k] = v
		}
		cp["role"] = "user"
		out[i] = cp
	}
	if out == nil {
		return ov
	}
	if ov == nil {
		return &tn.LLMOverride{Messages: out}
	}
	cp := *ov
	cp.Messages = out
	return &cp
}

// scrubEmptyText drops assistant text blocks that are "" from the call about
// to be made, and an assistant message left with nothing. Toolnexus stores
// them when the model streams an empty text block (Anthropic does before a
// tool call, and a reply cut off at the output limit can be only that), and
// Anthropic then rejects the next request: "text content blocks must be
// non-empty". Fixed here until toolnexus stops saving them; the override keeps
// whatever compaction chose. Neighbouring user turns are left to the API,
// which merges consecutive ones.
func scrubEmptyText(ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	msgs := ev.Messages
	if ov != nil && ov.Messages != nil {
		msgs = ov.Messages
	}
	var out []any
	changed := false
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		blocks, isList := []any(nil), false
		if ok && mm["role"] == "assistant" {
			blocks, isList = mm["content"].([]any)
		}
		if !isList || len(blocks) == 0 {
			out = append(out, m)
			continue
		}
		var kept []any
		for _, b := range blocks {
			if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
				if t, _ := bm["text"].(string); strings.TrimSpace(t) == "" {
					continue
				}
			}
			kept = append(kept, b)
		}
		if len(kept) == len(blocks) {
			out = append(out, m)
			continue
		}
		changed = true
		if len(kept) == 0 {
			continue
		}
		cp := make(map[string]any, len(mm))
		for k, v := range mm {
			cp[k] = v
		}
		cp["content"] = kept
		out = append(out, cp)
	}
	if !changed {
		return ov
	}
	if ov == nil {
		return &tn.LLMOverride{Messages: out}
	}
	cp := *ov
	cp.Messages = out
	return &cp
}
