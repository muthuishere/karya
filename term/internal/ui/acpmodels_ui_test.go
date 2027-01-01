package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/muthuishere/karya/term/internal/wire"
)

func TestModelPickerShowsTheAgentsNames(t *testing.T) {
	items := modelItems("current x\n\nClaude Code (ACP)  (claude, 2 models)\n▶ claude/default  [Default (recommended)]  (default)\n  claude/opus  [Opus 5.6]  200k")
	if len(items) != 3 || items[1].value != "claude/default" || !items[1].current || items[2].detail != "Opus 5.6 · 200k" || items[2].value != "claude/opus" {
		t.Fatalf("items = %+v", items)
	}
}

func TestHarnessIsAskedAgainAfterTheModelFlag(t *testing.T) {
	m, r := newM(t, Config{Model: "claude/opus", SwitchModel: "claude/opus"}, 140, 30)
	m.Init()
	n := len(r.queries("harness"))
	m.Update(InMsg{wire.Result{Query: "model", Output: "anthropic/x → claude/opus; prompt cache starts cold"}})
	if len(r.queries("harness")) <= n {
		t.Fatal("the bar keeps the harness of the model before --model")
	}
}

// The footer said codemode for an agent that runs its own tools.
func TestHarnessIsAskedAgainWhenTheModelChanges(t *testing.T) {
	m, r := newM(t, Config{}, 140, 30)
	m.Init()
	n := len(r.queries("harness"))
	m.setModel("claude/sonnet")
	if len(r.queries("harness")) != n+1 {
		t.Fatal("the harness was not asked again")
	}
	m.setModel("claude/sonnet")
	if len(r.queries("harness")) != n+1 {
		t.Fatal("asked again without a change")
	}
	m.Update(InMsg{wire.Result{Query: "harness", Output: "harness: standard (provider brings its own tools)"}})
	if s := ansi.Strip(m.View().Content); !strings.Contains(s, "harness off (claude's own tools)") {
		t.Fatalf("the bar does not say that no harness applies:\n%s", s)
	}
	m.Update(InMsg{wire.Result{Query: "harness", Output: "harness: codemode (session override)"}})
	if s := ansi.Strip(m.View().Content); !strings.Contains(s, "harness codemode") {
		t.Fatalf("bar:\n%s", s)
	}
	m.Update(InMsg{wire.Result{Query: "harness", Output: "harness: standard (built-in default)"}})
	if s := ansi.Strip(m.View().Content); !strings.Contains(s, "harness standard") {
		t.Fatalf("bar:\n%s", s)
	}
}
