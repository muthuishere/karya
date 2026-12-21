package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Where an automatic compaction cuts the history. The toolnexus compactor cuts
// only before a user's message. In a turn that is longer than the tail to keep
// that is the turn's own prompt, so only what came before the turn was folded
// (next time: only the last summary), again and again, while the turn itself
// kept growing. Here such a turn is cut inside, before one of the model's
// messages: every tool call before it has its result by then.

// errLittleToFree is a compaction that is not worth its summary call.
var errLittleToFree = errors.New("too little of the context can be summarized away")

// summaryHead starts the message that stands for a summarized history. It is a
// system message, which Anthropic gets as a user's (systemToUser).
const summaryHead = "[Summary of earlier conversation]\n"

// foldPlan is a history split for a compaction: system, then prompt (the
// request the work in tail is for, when the cut is inside a turn), a summary
// of older, and tail.
type foldPlan struct{ system, older, prompt, tail []any }

// planFold splits msgs so that the kept tail is as large as fits keepTail
// tokens; ok=false when there is nothing to summarize.
func planFold(msgs []any, keepTail int) (f foldPlan, ok bool) {
	head := len(leadingSystem(msgs))
	f.system = msgs[:head]
	// Newest to oldest: the earliest cut before a user's prompt and before a
	// model message that fits, and the newest of each.
	prompt, step, newest, newestSize, last, size := -1, -1, -1, 0, -1, 0
	for i := len(msgs) - 1; i >= head; i-- {
		size += estimateTokens(msgs[i : i+1])
		switch {
		case midTurnMail(msgs, i): // no turn starts there
		case isUserPrompt(msgs[i]):
			if last < 0 {
				last = i
			}
			if size <= keepTail {
				prompt = i
			}
		case hasRole(msgs[i], "assistant"):
			if newest < 0 {
				newest, newestSize = i, size
			}
			if size <= keepTail {
				step = i
			}
		}
	}
	if prompt >= 0 { // whole turns fit
		f.older, f.tail = msgs[head:prompt], msgs[prompt:]
		return f, len(f.older) > 0
	}
	if step < 0 && newest > last {
		if step = newest; newestSize > 2*keepTail { // it would fill the context by itself
			step = len(msgs)
			for step > head && midTurnMail(msgs, step-1) { // not read yet: kept as it is
				step--
			}
		}
	}
	switch {
	case step > last+1: // inside the newest turn
		f.older, f.tail = msgs[head:step], msgs[step:]
		if last >= 0 {
			f.prompt = msgs[last : last+1]
		}
	case last >= 0: // the newest turn has no earlier step to fold
		f.older, f.tail = msgs[head:last], msgs[last:]
	}
	return f, len(f.older) > 0
}

// foldHistory replaces the older part of ev's messages by its summary, keeping
// about keepTail tokens of the newest ones as they are, and at most half of
// them. It fails without asking for a summary when that cannot free minFree
// tokens, and after it when it did not.
// With keepTail 0 nothing newer than the last prompt is kept.
//
// before is the size of the request the provider last reported, brought up to
// date; what is freed is Karya's own estimate of the messages. So the estimate
// is scaled to the provider's count, and the size after is before less that:
// a measured size and an estimate do not compare.
func foldHistory(ev tn.BeforeLLMEvent, before, keepTail, minFree int, summarize func([]any) (string, error)) (*tn.LLMOverride, *Compaction, error) {
	msgs := ev.Messages
	minFree = max(minFree, 1)
	size := estimateTokens(msgs)
	scale := 1.0
	if all := size + estimateTools(ev.Tools); all > 0 && before > 0 {
		scale = max(1, float64(before)/float64(all)) // an estimate alone (no report yet) leaves the tools out
	}
	real := func(est int) int { return int(float64(est) * scale) }
	body := msgs[len(leadingSystem(msgs)):]
	f, ok := planFold(msgs, min(int(float64(keepTail)/scale), estimateTokens(body)/2))
	if !ok || real(estimateTokens(f.older)-estimateTokens(f.prompt)) < minFree {
		return nil, nil, errLittleToFree
	}
	summary, err := summarize(f.older)
	if err != nil {
		return nil, nil, err
	}
	text := summaryHead
	if len(f.prompt) > 0 {
		text += "(It includes the work done so far on the request before it.)\n"
	}
	out := make([]any, 0, len(f.system)+1+len(f.prompt)+len(f.tail))
	out = append(out, f.system...)
	out = append(out, f.prompt...)
	out = append(out, map[string]any{"role": "system", "content": text + summary})
	out = append(out, f.tail...)
	freed := real(size - estimateTokens(out))
	if freed < minFree {
		return nil, nil, fmt.Errorf("%w: the summary would free about %d tokens", errLittleToFree, max(freed, 0))
	}
	return &tn.LLMOverride{Messages: out}, &Compaction{TokensBefore: before, TokensAfter: max(before-freed, 0), Summary: summary}, nil
}

// estimateTools is the size of a request's tool definitions, by the same rule
// as estimateTokens: four characters to a token.
func estimateTools(tools any) int {
	b, err := json.Marshal(tools)
	if err != nil || string(b) == "null" {
		return 0
	}
	return len(b) / 4
}

func hasRole(m any, role string) bool {
	r, _ := roleOf(m)
	return r == role
}

// leadingSystem is the system prompt at the start of msgs, if it is there.
func leadingSystem(msgs []any) []any {
	if len(msgs) > 0 && hasRole(msgs[0], "system") && !isSummary(msgs[0]) {
		return msgs[:1]
	}
	return nil
}

func isSummary(m any) bool {
	mm, _ := asMap(m)
	s, _ := mm["content"].(string)
	return strings.HasPrefix(s, summaryHead)
}

// midTurnMail reports whether msgs[i] is a message another agent sent into the
// middle of a turn (mailbox.go): it follows a tool's result, or the summary of
// the work on the prompt before it. One that began a turn follows neither.
func midTurnMail(msgs []any, i int) bool {
	if !isMail(msgs[i]) {
		return false
	}
	for i--; i >= 0 && isMail(msgs[i]); i-- {
	}
	if i >= 0 && isSummary(msgs[i]) {
		return i > 0 && isUserPrompt(msgs[i-1])
	}
	return i >= 0 && (hasRole(msgs[i], "tool") || hasRole(msgs[i], "user") && !isUserPrompt(msgs[i]))
}

// isUserPrompt reports whether m is a user's message, not one of the two that
// Anthropic's dialect also sends under the user role: tool results and a
// summary.
func isUserPrompt(m any) bool {
	if !hasRole(m, "user") || isSummary(m) {
		return false
	}
	mm, _ := asMap(m)
	bs, _ := mm["content"].([]any)
	for _, b := range bs {
		if bm, _ := asMap(b); bm["type"] == "tool_result" {
			return false
		}
	}
	return true
}
