package server

import (
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// defaultAnthropicMaxOutput is the max_tokens Karya asks the Anthropic API for
// when a model sets no maxOutput. Toolnexus's own 4096 cuts a reply off in the
// middle of a long tool call (a big heredoc or file write): the call then has
// no arguments, and a compaction summary is cut short the same way. Every
// current Claude model allows at least this much.
const defaultAnthropicMaxOutput = 16384

// isAnthropicAPI: the real API only. Anthropic-compatible endpoints of other
// vendors can allow less, so they keep the request as it was.
func isAnthropicAPI(baseURL string) bool {
	return strings.Contains(strings.ToLower(baseURL), "://api.anthropic.com")
}

// modelParams wraps a request-body transform with the provider's and model's
// settings: max_tokens from MaxOutput when the body sets none (an anthropic
// body always carries toolnexus's 4096 default, so MaxOutput replaces it there),
// Thinking (mapped to the provider's wire dialect for any API URL, not gated on
// model names), and each Params key the body does not already have. The inner
// transform (prompt-cache marks) runs after, on the merged body.
func modelParams(p Provider, next func(map[string]any) map[string]any) func(map[string]any) map[string]any {
	maxOut := p.MaxOutput
	if maxOut <= 0 && p.Style == tn.StyleAnthropic && isAnthropicAPI(p.BaseURL) {
		maxOut = defaultAnthropicMaxOutput // not toolnexus's 4096: a long tool call must not be cut off
	}
	if maxOut <= 0 && len(p.Params) == 0 && strings.TrimSpace(p.Thinking) == "" {
		return func(body map[string]any) map[string]any { return next0(next, explainCorrective(body)) }
	}
	return func(body map[string]any) map[string]any {
		if body == nil {
			return next0(next, body)
		}
		explainCorrective(body)
		if _, ok := body["max_tokens"]; maxOut > 0 && (!ok || p.Style == tn.StyleAnthropic) {
			body["max_tokens"] = maxOut
		}
		applyThinking(p.Style, p.Thinking, body)
		for k, v := range p.Params {
			if _, ok := body[k]; !ok {
				body[k] = v
			}
		}
		return next0(next, body)
	}
}

// applyThinking injects provider-dialect thinking/reasoning params into body
// when level is set (low, medium, high, adaptive, on). Works for any API URL.
func applyThinking(style tn.ClientStyle, level string, body map[string]any) {
	lv := strings.ToLower(strings.TrimSpace(level))
	if lv == "" || lv == "off" || lv == "none" || lv == "disabled" {
		return
	}
	if style == tn.StyleAnthropic {
		if _, exists := body["thinking"]; exists {
			return
		}
		if lv == "adaptive" {
			body["thinking"] = map[string]any{"type": "adaptive"}
			return
		}
		budget := 8192
		switch lv {
		case "low":
			budget = 2048
		case "high":
			budget = 16384
		}
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		// Anthropic requires max_tokens > budget_tokens.
		cur, _ := body["max_tokens"].(int)
		if cur <= budget {
			body["max_tokens"] = budget + 4096
		}
		return
	}
	if _, exists := body["reasoning_effort"]; exists {
		return
	}
	effort := lv
	if effort == "on" || effort == "adaptive" {
		effort = "medium"
	}
	body["reasoning_effort"] = effort
}

func next0(next func(map[string]any) map[string]any, body map[string]any) map[string]any {
	if next == nil {
		return body
	}
	return next(body)
}
