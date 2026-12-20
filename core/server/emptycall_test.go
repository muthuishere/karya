package server

import (
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

// A reply cut off at the output limit while it writes a tool call arrives as
// the tool with no arguments. The model should be told why, not just
// "bash: command is required", and the user must not be asked to approve it.
func TestEmptyToolCallIsExplainedAndNeverAsksForApproval(t *testing.T) {
	h := start(t, reply{tool: "bash", args: `{}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "write the site"})
	frames := c.until(wire.KindDone)
	for _, f := range frames {
		if f.Kind == wire.KindAsk {
			t.Fatalf("asked to approve a call with no arguments: %+v", f)
		}
	}
	res := toolResult(frames)
	if res == nil || !res.IsError {
		t.Fatalf("tool result = %+v", res)
	}
	for _, want := range []string{"no arguments", "output limit", "write"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("message %q lacks %q", res.Output, want)
		}
	}
}

func TestEmptyCallOnlyForToolsThatNeedArguments(t *testing.T) {
	for name, input := range map[string]map[string]any{
		"bash": {}, "write": {}, "edit": {}, "apply_patch": {}, "call_tool": {"name": "bash", "arguments": map[string]any{}},
	} {
		if emptyCallResult(name, input) == nil {
			t.Errorf("%s with no arguments was let through", name)
		}
	}
	if emptyCallResult("bash", map[string]any{"command": "ls"}) != nil {
		t.Error("a real bash call was stopped")
	}
	if emptyCallResult("agents_list", map[string]any{}) != nil {
		t.Error("a tool that takes no arguments was stopped")
	}
}
