package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func TestUsageCacheTokenTracking(t *testing.T) {
	m, _ := newM(t, Config{Model: "anthropic/sonnet", Folder: "proj"}, 110, 40)
	m.Update(InBatch{
		wire.Queued{Position: 0, Prompt: "inspect"},
		wire.Usage{Model: "anthropic/sonnet", Input: 200, Output: 100, CacheRead: 700, CacheWrite: 100},
		wire.Done{},
	})

	if m.stats.cacheRead != 700 || m.stats.cacheWrite != 100 {
		t.Fatalf("stats cache = read:%d write:%d, want 700/100", m.stats.cacheRead, m.stats.cacheWrite)
	}
	ms := m.stats.models["anthropic/sonnet"]
	if ms == nil || ms.cacheRead != 700 || ms.cacheWrite != 100 {
		t.Fatalf("modelStat = %+v, want cacheRead=700 cacheWrite=100", ms)
	}

	typeIn(m, "/usage")
	m.Update(kp("enter"))
	v := ansi.Strip(m.ViewString())
	for _, want := range []string{"200 in · 100 out", "700 read · 100 write", "70% hit"} {
		if !strings.Contains(v, want) {
			t.Fatalf("overview missing %q:\n%s", want, v)
		}
	}
}

func TestUsageCommandSendsQueryWithArgs(t *testing.T) {
	m, r := newM(t, Config{Model: "anthropic/sonnet", Folder: "proj"}, 110, 40)
	typeIn(m, "/usage week folder")
	m.Update(kp("enter"))
	q := r.queries("usage")
	if len(q) != 1 || q[0].Arg != "week folder" {
		t.Fatalf("usage queries = %#v, want 1 with arg %q", q, "week folder")
	}
}

func TestUsageServerReportCostsAndBreakdowns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		payload   string
		wantCost  string
		wantModel string
		wantRole  string
	}{
		{
			name: "estimated cost with array breakdowns",
			payload: `{
				"period": "week",
				"scope": "folder",
				"since": "2026-12-12",
				"prices_updated": "2026-12-01",
				"prices_file": "~/.karya/prices.json",
				"input": 1000,
				"output": 500,
				"cache_read": 3000,
				"cache_write": 1000,
				"calls": 4,
				"cost_usd": 0.1234,
				"cost_status": "estimated",
				"by_model": [
					{"model": "anthropic/claude-sonnet", "input": 1000, "output": 500, "cache_read": 3000, "cache_write": 1000, "calls": 4, "cost_usd": 0.1234, "cost_status": "estimated"}
				],
				"by_role": [
					{"role": "main", "input": 800, "output": 400, "cache_read": 2500, "cache_write": 800, "calls": 3, "cost_usd": 0.1000, "cost_status": "estimated"},
					{"role": "subagent", "input": 200, "output": 100, "cache_read": 500, "cache_write": 200, "calls": 1, "cost_usd": 0.0234, "cost_status": "estimated"}
				]
			}`,
			wantCost:  "$0.1234 (est.)",
			wantModel: "anthropic/claude-sonnet",
			wantRole:  "subagent",
		},
		{
			name: "unknown cost with map breakdowns",
			payload: `{
				"period": "today",
				"scope": "all",
				"since": "2026-12-19",
				"input": 500,
				"output": 200,
				"cache_read": 0,
				"cache_write": 0,
				"calls": 2,
				"cost_usd": 0,
				"cost_status": "unknown",
				"by_model": {
					"custom/local-llm": {"input": 500, "output": 200, "calls": 2, "cost_status": "unknown"}
				},
				"by_role": {
					"main": {"input": 500, "output": 200, "calls": 2, "cost_status": "unknown"}
				}
			}`,
			wantCost:  "unknown",
			wantModel: "custom/local-llm",
			wantRole:  "main",
		},
		{
			name: "na cost",
			payload: `{
				"period": "all",
				"scope": "all",
				"input": 200,
				"output": 50,
				"cache_read": 0,
				"cache_write": 0,
				"calls": 1,
				"cost_usd": 0,
				"cost_status": "na",
				"by_model": [],
				"by_role": []
			}`,
			wantCost: "n/a",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newM(t, Config{Model: "anthropic/sonnet", Folder: "proj"}, 120, 40)
			typeIn(m, "/usage week")
			m.Update(kp("enter"))
			m.Update(InMsg{wire.Result{Query: "usage", Output: tc.payload}})

			v := ansi.Strip(m.ViewString())
			if !strings.Contains(v, tc.wantCost) {
				t.Fatalf("overview missing cost %q:\n%s", tc.wantCost, v)
			}
			if !strings.Contains(v, "prices.json") {
				t.Fatalf("overview missing prices.json note:\n%s", v)
			}
			if tc.wantModel != "" {
				// Switch to Models tab.
				m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				mv := ansi.Strip(m.ViewString())
				if !strings.Contains(mv, tc.wantModel) {
					t.Fatalf("Models tab missing %q:\n%s", tc.wantModel, mv)
				}
			}
			if tc.wantRole != "" {
				// Switch to Roles tab.
				m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				rv := ansi.Strip(m.ViewString())
				if !strings.Contains(rv, tc.wantRole) {
					t.Fatalf("Roles tab missing %q:\n%s", tc.wantRole, rv)
				}
			}
		})
	}
}

func TestUsageFallbackOnOlderServerUnknownQuery(t *testing.T) {
	m, _ := newM(t, Config{Model: "anthropic/sonnet", Folder: "proj"}, 110, 40)
	m.Update(InBatch{
		wire.Queued{Position: 0, Prompt: "hi"},
		wire.Usage{Model: "anthropic/sonnet", Input: 1200, Output: 300},
		wire.Done{},
	})

	typeIn(m, "/usage")
	m.Update(kp("enter"))
	// Older server returns unknown query error.
	m.Update(InMsg{wire.Result{Query: "usage", Error: true, Output: "unknown query: usage"}})

	if m.pick == nil {
		t.Fatalf("picker closed on unknown query; want local live session fallback")
	}
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "1.2k in · 300 out") {
		t.Fatalf("fallback view missing live session stats:\n%s", v)
	}
}
