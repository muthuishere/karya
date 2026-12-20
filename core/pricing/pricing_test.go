package pricing

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestDefaultPrices(t *testing.T) {
	tbl := Default()
	if tbl.Updated == "" {
		t.Fatal("Default().Updated is empty")
	}

	// Anthropic claude-sonnet-5-5: 3/15/0.30/3.75 per 1M tokens.
	usd, status := tbl.Cost("anthropic", "claude-sonnet-5-5", 1_000_000, 1_000_000, 1_000_000, 1_000_000)
	if status != StatusEstimated {
		t.Fatalf("claude-sonnet-5-5 status = %q, want %q", status, StatusEstimated)
	}
	want := 3.0 + 15.0 + 0.30 + 3.75
	if !almostEqual(usd, want) {
		t.Fatalf("claude-sonnet-5-5 cost = %f, want %f", usd, want)
	}

	// Common model families all resolve as estimated.
	known := [][2]string{
		{"anthropic", "claude-sonnet-4-5"},
		{"anthropic", "claude-opus-4-6"},
		{"anthropic", "claude-haiku-4-5"},
		{"", "claude-sonnet-5-5"},
		{"openrouter", "anthropic/claude-sonnet-5-5"},
		{"openai", "gpt-5"},
		{"openai", "gpt-5-mini"},
		{"openai", "gpt-4o"},
		{"openai", "gpt-4o-mini"},
		{"openai", "gpt-4.1"},
		{"openai", "o3"},
		{"openai", "o4-mini"},
		{"google", "gemini-2.5-pro"},
		{"google", "gemini-2.5-flash"},
		{"deepseek", "deepseek-chat"},
		{"deepseek", "deepseek-reasoner"},
		{"xai", "grok-3"},
		{"xai", "grok-3-mini"},
	}
	for _, km := range known {
		c, st := tbl.Cost(km[0], km[1], 100_000, 50_000, 0, 0)
		if st != StatusEstimated || c <= 0 {
			t.Errorf("Cost(%q, %q) = (%f, %q), want (>0, %q)", km[0], km[1], c, st, StatusEstimated)
		}
	}

	// Longest prefix wins: gpt-5-mini is cheaper than gpt-5.
	cMini, _ := tbl.Cost("openai", "gpt-5-mini-2026", 1_000_000, 0, 0, 0)
	cFull, _ := tbl.Cost("openai", "gpt-5-2026", 1_000_000, 0, 0, 0)
	if !(cMini < cFull) {
		t.Errorf("gpt-5-mini (%f) should be cheaper than gpt-5 (%f)", cMini, cFull)
	}
}

func TestLocalAndACPModelsAreNA(t *testing.T) {
	tbl := Default()
	naModels := [][2]string{
		{"ollama", "llama3.2"},
		{"lmstudio", "qwen2.5-coder"},
		{"claude", "default"},
		{"codex", "default"},
	}
	for _, m := range naModels {
		usd, st := tbl.Cost(m[0], m[1], 100_000, 50_000, 0, 0)
		if st != StatusNA || usd != 0 {
			t.Errorf("Cost(%q, %q) = (%f, %q), want (0, %q)", m[0], m[1], usd, st, StatusNA)
		}
	}
}

func TestUnknownModelIsUnknownNeverZeroEstimated(t *testing.T) {
	tbl := Default()
	usd, st := tbl.Cost("custom", "mystery-model-99", 100_000, 50_000, 0, 0)
	if st != StatusUnknown || usd != 0 {
		t.Fatalf("unknown model Cost = (%f, %q), want (0, %q)", usd, st, StatusUnknown)
	}
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	tbl := Load(filepath.Join(t.TempDir(), "does-not-exist.json"))
	usd, st := tbl.Cost("anthropic", "claude-sonnet-5-5", 1_000_000, 0, 0, 0)
	if st != StatusEstimated || !almostEqual(usd, 3.0) {
		t.Fatalf("missing file Load: Cost = (%f, %q), want (3.0, %q)", usd, st, StatusEstimated)
	}
}

func TestLoadUserOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.json")
	content := `{
		"updated": "2026-12-25",
		"models": {
			"anthropic/claude-sonnet-5-5": {"input": 10.0, "output": 20.0, "cache_read": 1.0, "cache_write": 5.0},
			"claude-sonnet-5-5": {"input": 4.0, "output": 8.0},
			"corp-*": {"input": 2.0, "output": 6.0},
			"internal/free-model": {"na": true}
		}
	}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	tbl := Load(path)
	if tbl.Updated != "2026-12-25" {
		t.Fatalf("Updated = %q, want 2026-12-25", tbl.Updated)
	}

	// Exact provider/model wins over bare model and shipped prefix.
	usd, st := tbl.Cost("anthropic", "claude-sonnet-5-5", 1_000_000, 1_000_000, 0, 0)
	if st != StatusEstimated || !almostEqual(usd, 30.0) {
		t.Fatalf("provider/model override = (%f, %q), want (30.0, estimated)", usd, st)
	}

	// Bare model override wins over shipped prefix for other providers.
	usd, st = tbl.Cost("openrouter", "claude-sonnet-5-5", 1_000_000, 1_000_000, 0, 0)
	if st != StatusEstimated || !almostEqual(usd, 12.0) {
		t.Fatalf("bare model override = (%f, %q), want (12.0, estimated)", usd, st)
	}

	// Custom prefix override works.
	usd, st = tbl.Cost("mybox", "corp-llm-v2", 500_000, 500_000, 0, 0)
	if st != StatusEstimated || !almostEqual(usd, 4.0) {
		t.Fatalf("prefix override = (%f, %q), want (4.0, estimated)", usd, st)
	}

	// Custom NA override works.
	usd, st = tbl.Cost("internal", "free-model", 100_000, 100_000, 0, 0)
	if st != StatusNA || usd != 0 {
		t.Fatalf("NA override = (%f, %q), want (0, na)", usd, st)
	}

	// Non-overridden shipped defaults remain intact.
	usd, st = tbl.Cost("openai", "gpt-4o", 1_000_000, 0, 0, 0)
	if st != StatusEstimated || !almostEqual(usd, 2.5) {
		t.Fatalf("shipped default gpt-4o = (%f, %q), want (2.5, estimated)", usd, st)
	}
}
