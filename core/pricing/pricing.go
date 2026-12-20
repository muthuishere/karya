// Package pricing estimates token costs from shipped defaults merged with the
// user's ~/.karya/prices.json overrides. Unknown models report "unknown"
// (never $0 estimated), and local/subscription models report "na".
package pricing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Cost status values returned by Table.Cost.
const (
	StatusEstimated = "estimated"
	StatusUnknown   = "unknown"
	StatusNA        = "na"
)

// Price is a model's token pricing in USD per 1M tokens.
type Price struct {
	Input      float64 `json:"input,omitempty"`
	Output     float64 `json:"output,omitempty"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
	NA         bool    `json:"na,omitempty"`
}

// Table holds model prices and the date they were last updated.
type Table struct {
	Updated string           `json:"updated,omitempty"`
	Models  map[string]Price `json:"models,omitempty"`
}

// DefaultPath returns the user's prices override path (~/.karya/prices.json).
func DefaultPath(home string) string {
	return filepath.Join(home, ".karya", "prices.json")
}

// Default returns a fresh copy of the shipped default pricing table.
func Default() *Table {
	return &Table{
		Updated: "2026-12-20",
		Models: map[string]Price{
			// Anthropic
			"claude-sonnet-5*":   {Input: 3.00, Output: 15.00, CacheRead: 0.30, CacheWrite: 3.75},
			"claude-sonnet-4*":   {Input: 3.00, Output: 15.00, CacheRead: 0.30, CacheWrite: 3.75},
			"claude-opus-4*":     {Input: 15.00, Output: 75.00, CacheRead: 1.50, CacheWrite: 18.75},
			"claude-haiku-4*":    {Input: 0.80, Output: 4.00, CacheRead: 0.08, CacheWrite: 1.00},
			"claude-3-5-sonnet*": {Input: 3.00, Output: 15.00, CacheRead: 0.30, CacheWrite: 3.75},
			"claude-3-5-haiku*":  {Input: 0.80, Output: 4.00, CacheRead: 0.08, CacheWrite: 1.00},

			// OpenAI
			"gpt-5-mini*":   {Input: 0.25, Output: 2.00, CacheRead: 0.025},
			"gpt-5*":        {Input: 1.25, Output: 10.00, CacheRead: 0.125},
			"gpt-4.1-mini*": {Input: 0.40, Output: 1.60, CacheRead: 0.10},
			"gpt-4.1-nano*": {Input: 0.10, Output: 0.40, CacheRead: 0.025},
			"gpt-4.1*":      {Input: 2.00, Output: 8.00, CacheRead: 0.50},
			"gpt-4o-mini*":  {Input: 0.15, Output: 0.60, CacheRead: 0.075},
			"gpt-4o*":       {Input: 2.50, Output: 10.00, CacheRead: 1.25},
			"o3-mini*":      {Input: 1.10, Output: 4.40, CacheRead: 0.55},
			"o3*":           {Input: 2.00, Output: 8.00, CacheRead: 0.50},
			"o4-mini*":      {Input: 1.10, Output: 4.40, CacheRead: 0.275},

			// Google Gemini
			"gemini-2.5-pro*":        {Input: 1.25, Output: 10.00, CacheRead: 0.3125},
			"gemini-2.5-flash-lite*": {Input: 0.10, Output: 0.40, CacheRead: 0.025},
			"gemini-2.5-flash*":      {Input: 0.15, Output: 0.60, CacheRead: 0.0375},
			"gemini-2.0-flash*":      {Input: 0.10, Output: 0.40, CacheRead: 0.025},
			"gemini-3-pro*":          {Input: 1.25, Output: 10.00, CacheRead: 0.3125},
			"gemini-3-flash*":        {Input: 0.15, Output: 0.60, CacheRead: 0.0375},

			// DeepSeek
			"deepseek-reasoner*": {Input: 0.55, Output: 2.19, CacheRead: 0.14},
			"deepseek-chat*":     {Input: 0.27, Output: 1.10, CacheRead: 0.07},
			"deepseek-*":         {Input: 0.27, Output: 1.10, CacheRead: 0.07},

			// xAI
			"grok-3-mini*": {Input: 0.30, Output: 0.50, CacheRead: 0.075},
			"grok-3*":      {Input: 3.00, Output: 15.00, CacheRead: 0.75},
			"grok-*":       {Input: 3.00, Output: 15.00, CacheRead: 0.75},

			// Local & ACP / subscription providers
			"ollama/*":   {NA: true},
			"lmstudio/*": {NA: true},
			"claude/*":   {NA: true},
			"codex/*":    {NA: true},
			"copilot/*":  {NA: true},
			"kimi/*":     {NA: true},
			"agy/*":      {NA: true},
			"opencode/*": {NA: true},
			"devin/*":    {NA: true},
			"grok/*":     {NA: true},
		},
	}
}

// Load starts with shipped defaults and merges the JSON file at path if
// present. A missing or unreadable file returns the shipped defaults.
func Load(path string) *Table {
	t := Default()
	if path == "" {
		return t
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return t
	}
	var user Table
	if err := json.Unmarshal(b, &user); err != nil {
		return t
	}
	if strings.TrimSpace(user.Updated) != "" {
		t.Updated = strings.TrimSpace(user.Updated)
	}
	for k, v := range user.Models {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk != "" {
			t.Models[nk] = v
		}
	}
	return t
}

// Lookup finds the price entry for (provider, model) using precedence:
// exact "provider/model" > exact "model" > exact bare model (after last '/') >
// longest matching "provider/prefix*" > longest matching "prefix*" against
// model or bare model.
func (t *Table) Lookup(provider, model string) (Price, bool) {
	if t == nil || len(t.Models) == 0 {
		return Price{}, false
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	mod := strings.ToLower(strings.TrimSpace(model))
	if prov == "" {
		if p, m, ok := strings.Cut(mod, "/"); ok {
			prov, mod = p, m
		}
	}
	full := mod
	if prov != "" && mod != "" {
		full = prov + "/" + mod
	}
	bare := mod
	if i := strings.LastIndex(mod, "/"); i >= 0 && i+1 < len(mod) {
		bare = mod[i+1:]
	}

	// 1. Exact matches.
	if prov != "" && mod != "" {
		if p, ok := t.Models[full]; ok {
			return p, true
		}
	}
	if mod != "" {
		if p, ok := t.Models[mod]; ok {
			return p, true
		}
	}
	if bare != "" && bare != mod {
		if p, ok := t.Models[bare]; ok {
			return p, true
		}
	}

	// 2. Prefix matches ending in "*".
	if prov != "" && mod != "" {
		if p, ok := t.longestPrefix(full, true); ok {
			return p, true
		}
	}
	if mod != "" {
		if p, ok := t.longestPrefix(mod, false); ok {
			return p, true
		}
	}
	if bare != "" && bare != mod {
		if p, ok := t.longestPrefix(bare, false); ok {
			return p, true
		}
	}
	return Price{}, false
}

func (t *Table) longestPrefix(target string, withSlash bool) (Price, bool) {
	var best Price
	bestLen := -1
	for k, v := range t.Models {
		if !strings.HasSuffix(k, "*") {
			continue
		}
		if strings.Contains(k, "/") != withSlash {
			continue
		}
		prefix := strings.TrimSuffix(k, "*")
		if strings.HasPrefix(target, prefix) && len(prefix) > bestLen {
			best, bestLen = v, len(prefix)
		}
	}
	return best, bestLen >= 0
}

// Cost estimates the USD cost for a single call or aggregate of token counts
// on (provider, model). Status is StatusEstimated, StatusUnknown, or StatusNA.
func (t *Table) Cost(provider, model string, in, out, cacheRead, cacheWrite int) (usd float64, status string) {
	p, ok := t.Lookup(provider, model)
	if !ok {
		return 0, StatusUnknown
	}
	if p.NA {
		return 0, StatusNA
	}
	cost := (float64(in)*p.Input +
		float64(out)*p.Output +
		float64(cacheRead)*p.CacheRead +
		float64(cacheWrite)*p.CacheWrite) / 1_000_000
	return cost, StatusEstimated
}
