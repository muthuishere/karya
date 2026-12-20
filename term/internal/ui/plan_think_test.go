package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

func TestThinkSlashCommandAndFooter(t *testing.T) {
	m, r := newM(t, Config{Model: "anthropic/sonnet"}, 120, 30)

	typeIn(m, "/think high")
	m.Update(kp("enter"))

	var got wire.Query
	for _, o := range r.out {
		if q, ok := o.(wire.Query); ok && q.Name == "think" {
			got = q
		}
	}
	if got.Name != "think" || got.Arg != "high" {
		t.Fatalf("expected think query with arg high, got %+v", got)
	}

	m.Update(InMsg{wire.Result{Query: "think", Output: "thinking: high (session override)\navailable: off, low, medium, high, adaptive, reset\napplies from the next message"}})
	if !strings.Contains(ansi.Strip(m.statusLine()), "think high") {
		t.Fatalf("footer should show think high: %q", ansi.Strip(m.statusLine()))
	}

	m.Update(InMsg{wire.Result{Query: "think", Output: "thinking: off (session override)\navailable: off, low, medium, high, adaptive, reset"}})
	if strings.Contains(ansi.Strip(m.statusLine()), "think ") {
		t.Fatalf("footer should hide think when off: %q", ansi.Strip(m.statusLine()))
	}
}

func TestPlanSlashCommandAndShiftTabCycle(t *testing.T) {
	m, r := newM(t, Config{Model: "anthropic/sonnet"}, 120, 30)

	// /plan sends query "plan"
	typeIn(m, "/plan")
	m.Update(kp("enter"))
	var found bool
	for _, o := range r.out {
		if q, ok := o.(wire.Query); ok && q.Name == "plan" && q.Arg == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected plan query, got %+v", r.out)
	}

	// Server confirms plan mode with swapped model.
	m.Update(InMsg{wire.Result{Query: "plan", Output: "plan mode: on (model: anthropic/opus)\nplan file: .karya/plans/s1.md"}})
	if st := m.CtlState(); st.Mode != "plan" || st.Model != "anthropic/opus" {
		t.Fatalf("ctl state after /plan: mode=%q model=%q", st.Mode, st.Model)
	}
	if info := ansi.Strip(m.infoLine()); !strings.Contains(info, "Plan") || !strings.Contains(info, "read-only") {
		t.Fatalf("infoLine in plan mode: %q", info)
	}

	// Submitting in plan mode sends Mode: "plan", Bypass: false.
	typeIn(m, "design it")
	m.Update(kp("enter"))
	sub := r.lastSubmit(t)
	if sub.Mode != "plan" || sub.Bypass {
		t.Fatalf("submit in plan mode: %+v", sub)
	}
	m.Update(InMsg{wire.Done{}})

	// /plan off exits plan mode and restores previous model.
	typeIn(m, "/plan off")
	m.Update(kp("enter"))
	m.Update(InMsg{wire.Result{Query: "plan", Output: "plan mode: off (restored anthropic/sonnet)"}})
	if st := m.CtlState(); st.Mode != "default" || st.Model != "anthropic/sonnet" {
		t.Fatalf("ctl state after /plan off: mode=%q model=%q", st.Mode, st.Model)
	}

	// shift+tab cycles default -> plan -> bypass -> default and keeps quiet plan queries silent.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.CtlState().Mode != "plan" {
		t.Fatalf("after 1st shift+tab: mode=%q", m.CtlState().Mode)
	}
	m.Update(InMsg{wire.Result{Query: "plan", Output: "plan mode: on (model: anthropic/opus)"}})
	if m.CtlState().Model != "anthropic/opus" {
		t.Fatalf("quiet plan on did not update model: %q", m.CtlState().Model)
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.CtlState().Mode != "bypass" {
		t.Fatalf("after 2nd shift+tab: mode=%q", m.CtlState().Mode)
	}
	m.Update(InMsg{wire.Result{Query: "plan", Output: "plan mode: off (restored anthropic/sonnet)"}})
	if m.CtlState().Mode != "bypass" || m.CtlState().Model != "anthropic/sonnet" {
		t.Fatalf("after quiet plan off during plan->bypass: mode=%q model=%q", m.CtlState().Mode, m.CtlState().Model)
	}

	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.CtlState().Mode != "default" {
		t.Fatalf("after 3rd shift+tab: mode=%q", m.CtlState().Mode)
	}
}
