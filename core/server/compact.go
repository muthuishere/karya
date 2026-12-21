package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Images                    int // of earlier prompts, folded into the summary: the model does not see them anymore
}

// imageNote is what the user is told about c's Images; "" = nothing.
func (c Compaction) imageNote() string {
	switch c.Images {
	case 0:
		return ""
	case 1:
		return "1 image from an earlier prompt is now only text in the summary, so the model does not see it anymore. Paste it again if it is still needed."
	}
	return fmt.Sprintf("%d images from earlier prompts are now only text in the summary, so the model does not see them anymore. Paste them again if they are still needed.", c.Images)
}

// compacted reports c to the user, with what it did to their images.
func (h TurnHooks) compacted(c Compaction) {
	if h.OnCompact != nil {
		h.OnCompact(c)
	}
	if s := c.imageNote(); s != "" && h.OnNotice != nil {
		h.OnNotice(s)
	}
}

// promptImages counts the images msgs' prompts carry, or get when the request
// is built (inlineImages).
func (e *Toolnexus) promptImages(session string, msgs []any) (n int) {
	for _, m := range msgs {
		if !isUserPrompt(m) {
			continue
		}
		mm, _ := asMap(m)
		if text, ok := loneText(mm["content"]); ok && !e.noInline(session) {
			n += len(e.markedImages(session, text))
		}
		_, had := replaceBinary([]any{m}, imageTypes, "")
		n += had
	}
	return n
}

var imageTypes = map[string]bool{"image": true, "image_url": true}

// imageTokens is about what a provider counts for an image. It goes by the
// picture's size, not by the bytes.
const imageTokens = 1600

// estimateTokens is agents.EstimateTokens, which goes by the length of the
// JSON, without an image's data: one screenshot would look like a full context.
func estimateTokens(msgs []any) int {
	light, n := replaceBinary(msgs, imageTypes, "")
	return agents.EstimateTokens(light) + n*imageTokens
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
		return an.tokens + estimateTokens(msgs[an.n:])
	}
	return estimateTokens(msgs)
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
	summarize := func(older []any) (string, error) { return e.summarizeHooked(ctx, session, p, older) }
	return &tn.Hooks{
		BeforeLLM: func(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
			// A tool result too big for the request (saved before the cap, or
			// over a small window) is clipped first, so neither the request
			// nor the summary call carries it (toolcap.go).
			clipped := false
			if msgs, ok := clipHistory(ev.Messages, historyBudget(p)); ok {
				ev.Messages, clipped = msgs, true
				e.anchors.set(session, anchor{}) // it described the unclipped prefix
			}
			var ov *tn.LLMOverride
			if tokens := countTokens(e.anchors.get(session), ev.Messages); e.compactDue(session, tokens, at) {
				// A compaction writes the prompt cache again, so it must free a
				// tenth of the context or it costs more than it saves.
				fold, done, err := foldHistory(ev, tokens, at/2, tokens/10, summarize)
				if err == nil {
					// The engine saves only the context it ends with, so log the
					// full history first; the store keeps it when the compacted
					// list is saved later.
					err = e.store.Save(session, ev.Messages)
				}
				if err != nil {
					if ctx.Err() != nil {
						return nil, err // cancelled: let the turn end
					}
					log.Printf("karyad: session %s: no compaction, keeping full context (%d tokens): %v", session, tokens, logSafe(p, err))
					e.compactLater(session, tokens, p)
				} else {
					ov = fold
					e.settleFolded(session, ev.Messages, fold.Messages)
					done.Images = e.promptImages(session, ev.Messages) - e.promptImages(session, fold.Messages)
					e.compactLater(session, done.TokensAfter, p) // counts while the context is still over the limit
					e.anchors.set(session, anchor{})             // the prefix it described is gone
					if onCompact != nil {
						onCompact(*done)
					}
					e.postCompact(ctx, session, p, *done)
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
	// A clipped transcript may fit as it is, but toolnexus re-sends only a
	// strictly shorter one: fold its older part into a summary too.
	tokens := countTokens(e.anchors.get(session), ev.Messages)
	if tokens <= p.planWindow()/2 && !clipped {
		return nil, nil
	}
	summarize := func(older []any) (string, error) { return e.summarizeHooked(ctx, session, p, older) }
	ov, done, err := foldHistory(ev, tokens, p.planWindow()/4, tokens/10, summarize)
	if errors.Is(err, errLittleToFree) { // one step fills the context: it goes into the summary too
		ov, done, err = foldHistory(ev, tokens, 0, 1, summarize)
	}
	if err != nil {
		log.Printf("karyad: session %s: overflow compaction failed: %v", session, logSafe(p, err))
		return nil, nil
	}
	if err := e.store.Save(session, ev.Messages); err != nil { // keep the full history, as proactive compaction does
		log.Printf("karyad: session %s: overflow compaction skipped, history not saved: %v", session, err)
		return nil, nil
	}
	e.settleFolded(session, ev.Messages, ov.Messages)
	e.anchors.set(session, anchor{})
	done.Images = e.promptImages(session, ev.Messages) - e.promptImages(session, ov.Messages)
	if ti, ok := ctx.Value(turnKey{}).(*turnInfo); ok {
		ti.h.compacted(*done)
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
	older, _ = replaceBinary(older, binaryTypes, "[an attachment, not shown here]") // its data as text would fill the context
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
