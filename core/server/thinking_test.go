package server

import (
	"context"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	tn "github.com/muthuishere/toolnexus/golang"
)

func TestParseThinking(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"off", "off", false},
		{"none", "off", false},
		{"disabled", "off", false},
		{"low", "low", false},
		{"medium", "medium", false},
		{"on", "medium", false},
		{"high", "high", false},
		{"adaptive", "adaptive", false},
		{" HIGH ", "high", false},
		{"turbo", "", true},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := ParseThinking(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseThinking(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseThinking(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestApplyThinkingAllDialects(t *testing.T) {
	// Anthropic style on any custom API URL.
	for _, tc := range []struct {
		level      string
		wantType   string
		wantBudget int
	}{
		{"low", "enabled", 2048},
		{"medium", "enabled", 8192},
		{"high", "enabled", 16384},
		{"adaptive", "adaptive", 0},
	} {
		body := map[string]any{"max_tokens": 4096}
		applyThinking(tn.StyleAnthropic, tc.level, body)
		th, ok := body["thinking"].(map[string]any)
		if !ok {
			t.Fatalf("anthropic %s: missing thinking in %v", tc.level, body)
		}
		if th["type"] != tc.wantType {
			t.Errorf("anthropic %s: type=%v want %s", tc.level, th["type"], tc.wantType)
		}
		if tc.wantBudget > 0 {
			if th["budget_tokens"] != tc.wantBudget {
				t.Errorf("anthropic %s: budget=%v want %d", tc.level, th["budget_tokens"], tc.wantBudget)
			}
			if maxTok, _ := body["max_tokens"].(int); maxTok <= tc.wantBudget {
				t.Errorf("anthropic %s: max_tokens=%d must exceed budget=%d", tc.level, maxTok, tc.wantBudget)
			}
		}
	}
	// Anthropic off: untouched.
	body := map[string]any{}
	applyThinking(tn.StyleAnthropic, "off", body)
	if _, ok := body["thinking"]; ok {
		t.Fatalf("anthropic off should not inject thinking: %v", body)
	}

	// OpenAI-compatible style on any custom API URL.
	for _, tc := range []struct {
		level string
		want  string
	}{
		{"low", "low"},
		{"medium", "medium"},
		{"high", "high"},
		{"adaptive", "medium"},
		{"on", "medium"},
	} {
		b := map[string]any{}
		applyThinking(tn.StyleOpenAI, tc.level, b)
		if b["reasoning_effort"] != tc.want {
			t.Errorf("openai %s: reasoning_effort=%v want %s", tc.level, b["reasoning_effort"], tc.want)
		}
	}
	b := map[string]any{}
	applyThinking(tn.StyleOpenAI, "off", b)
	if _, ok := b["reasoning_effort"]; ok {
		t.Fatalf("openai off should not inject reasoning_effort: %v", b)
	}
}

func TestThinkQuerySessionScopedAndDropsClient(t *testing.T) {
	t.Setenv("KARYA_THINKING", "")
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e, err := NewToolnexus(context.Background(), t.TempDir(), Provider{
		BaseURL:  "https://custom.llm.local/v1",
		Style:    tn.StyleOpenAI,
		Model:    "qwen3-32b",
		NoKey:    true,
		Thinking: "low",
	}, loader.Config{}, st)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	// Seed a cached client for s1 to verify /think drops it.
	e.cmu.Lock()
	e.clients["s1"] = &sessClient{session: "s1"}
	e.clients["s2"] = &sessClient{session: "s2"}
	e.cmu.Unlock()

	// Query without arg shows provider default.
	out, err := e.SetThinking("s1", "")
	if err != nil || !strings.Contains(out, "thinking: low (provider config)") {
		t.Fatalf("status: out=%q err=%v", out, err)
	}

	// Set s1 to high: drops s1 client only, does not affect s2.
	out, err = e.SetThinking("s1", "high")
	if err != nil || !strings.Contains(out, "thinking: high (session override)") {
		t.Fatalf("set high: out=%q err=%v", out, err)
	}
	e.cmu.Lock()
	_, s1Cached := e.clients["s1"]
	_, s2Cached := e.clients["s2"]
	e.cmu.Unlock()
	if s1Cached {
		t.Fatal("s1 client was not dropped after /think high")
	}
	if !s2Cached {
		t.Fatal("s2 client should not have been dropped")
	}

	p1, err := e.ProviderFor("s1")
	if err != nil || p1.Thinking != "high" {
		t.Fatalf("s1 thinking=%q err=%v, want high", p1.Thinking, err)
	}
	p2, err := e.ProviderFor("s2")
	if err != nil || p2.Thinking != "low" {
		t.Fatalf("s2 thinking=%q err=%v, want low", p2.Thinking, err)
	}

	// Override to off disables thinking even when provider config has "low".
	if _, err := e.SetThinking("s1", "off"); err != nil {
		t.Fatal(err)
	}
	p1, _ = e.ProviderFor("s1")
	if p1.Thinking != "off" {
		t.Fatalf("s1 thinking=%q, want off", p1.Thinking)
	}

	// Reset restores provider config.
	out, err = e.SetThinking("s1", "reset")
	if err != nil || !strings.Contains(out, "thinking: low (provider config)") {
		t.Fatalf("reset: out=%q err=%v", out, err)
	}

	// Invalid level returns an error and leaves state unchanged.
	if _, err := e.SetThinking("s1", "invalid"); err == nil {
		t.Fatal("expected error for invalid thinking level")
	}
}

func TestThinkPlanThinkingPrecedence(t *testing.T) {
	t.Setenv("KARYA_THINKING", "low")
	st, err := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e, err := NewToolnexus(context.Background(), t.TempDir(), Provider{
		BaseURL: "https://custom.llm.local/v1",
		Style:   tn.StyleAnthropic,
		Model:   "claude-sonnet",
		NoKey:   true,
	}, loader.Config{}, st)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	reg := &providers.Registry{
		Model:        "custom/fast",
		PlanModel:    "custom/deep",
		PlanThinking: "high",
		P: map[string]*providers.Provider{
			"custom": {
				ID:      "custom",
				Kind:    providers.KindHTTP,
				Style:   "anthropic",
				BaseURL: "https://custom.llm.local/v1",
				NoKey:   true,
				Models:  map[string]providers.Model{"fast": {}, "deep": {}},
				Default: "fast",
			},
		},
	}
	if err := e.UseRegistry(reg, "custom/fast"); err != nil {
		t.Fatal(err)
	}

	// Outside Plan Mode: falls back to KARYA_THINKING.
	p, _ := e.ProviderFor("s1")
	if p.Thinking != "low" {
		t.Fatalf("outside plan mode: thinking=%q want low", p.Thinking)
	}

	// In Plan Mode: planThinking wins over KARYA_THINKING.
	if _, err := e.EnterPlanMode("s1", ""); err != nil {
		t.Fatal(err)
	}
	p, _ = e.ProviderFor("s1")
	if p.Thinking != "high" {
		t.Fatalf("in plan mode: thinking=%q want high", p.Thinking)
	}

	// Explicit /think override wins even over planThinking.
	if _, err := e.SetThinking("s1", "adaptive"); err != nil {
		t.Fatal(err)
	}
	p, _ = e.ProviderFor("s1")
	if p.Thinking != "adaptive" {
		t.Fatalf("with /think override in plan mode: thinking=%q want adaptive", p.Thinking)
	}
}
