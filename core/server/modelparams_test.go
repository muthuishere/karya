package server

import (
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestModelParams(t *testing.T) {
	marked := func(b map[string]any) map[string]any { b["marked"] = true; return b }
	p := Provider{Style: tn.StyleOpenAI, MaxOutput: 4000, Params: map[string]any{"temperature": 0.2, "top_p": 0.9}}
	got := modelParams(p, marked)(map[string]any{"top_p": 0.5})
	if got["max_tokens"] != 4000 || got["temperature"] != 0.2 || got["top_p"] != 0.5 || got["marked"] != true {
		t.Fatalf("openai body: %v", got)
	}
	got = modelParams(p, nil)(map[string]any{"max_tokens": 77})
	if got["max_tokens"] != 77 {
		t.Fatalf("a request's own max_tokens must stay: %v", got)
	}
	p.Style = tn.StyleAnthropic
	if got = modelParams(p, nil)(map[string]any{"max_tokens": 4096}); got["max_tokens"] != 4000 {
		t.Fatalf("anthropic default must be replaced: %v", got)
	}
	if got = modelParams(Provider{}, marked)(map[string]any{}); got["marked"] != true || len(got) != 1 {
		t.Fatalf("no settings: %v", got)
	}
}

func TestCompactAtPerModel(t *testing.T) {
	for _, c := range []struct {
		p    Provider
		want int
	}{
		{Provider{ContextWindow: 100_000, CompactAt: 0.5}, 50_000},
		{Provider{ContextWindow: 100_000, CompactAt: 60_000}, 60_000},
		{Provider{ContextWindow: 100_000, CompactAt: 0.5, CompactFraction: -1}, 50_000},
		{Provider{ContextWindow: 100_000, CompactFraction: 0.7}, 70_000},
	} {
		if got := compactAt(c.p); got != c.want {
			t.Errorf("%+v: compactAt = %d, want %d", c.p, got, c.want)
		}
	}
}
