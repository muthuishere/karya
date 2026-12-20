package server

import (
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A reply cut off at max_tokens while it writes a tool call leaves the call
// with no arguments ("bash: command is required") and, with a prompt typed
// meanwhile, a history the API rejects. Toolnexus asks for 4096 tokens unless
// told otherwise, which a long heredoc or file write exceeds. On the real
// Anthropic API Karya asks for more; a model's own maxOutput still wins.
func TestAnthropicDefaultMaxTokensIsNotTheToolnexus4096(t *testing.T) {
	body := func() map[string]any { return map[string]any{"model": "m", "max_tokens": 4096} }
	run := func(p Provider) any {
		pass := func(b map[string]any) map[string]any { return b }
		return modelParams(p, pass)(body())["max_tokens"]
	}
	api := Provider{Style: tn.StyleAnthropic, BaseURL: "https://api.anthropic.com"}
	if got := run(api); got != defaultAnthropicMaxOutput {
		t.Errorf("anthropic default max_tokens = %v, want %d", got, defaultAnthropicMaxOutput)
	}
	api.MaxOutput = 2000
	if got := run(api); got != 2000 {
		t.Errorf("a model's maxOutput must win, got %v", got)
	}
	// compatible endpoints from other vendors may allow less: left as it was
	if got := run(Provider{Style: tn.StyleAnthropic, BaseURL: "https://api.example-proxy.dev/anthropic"}); got != 4096 {
		t.Errorf("a custom endpoint must keep the request as it was, got %v", got)
	}
	if got := run(Provider{Style: tn.StyleOpenAI, BaseURL: "https://api.openai.com/v1"}); got != 4096 {
		t.Errorf("openai style untouched, got %v", got)
	}
}
