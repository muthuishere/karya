//go:build !windows

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

// The standard harness's fixed cost: what every request carries before the
// user has typed a word. A tool is described once (in tool_search's list),
// not again in the system prompt, and tools that are rarely the first thing
// to reach for are named without a description.
func TestStandardBaselineStaysSmall(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply { return reply{text: "ok"} })
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	mustOK(t, e.runJSON(folder(t), "fake/m1", nil, "--bypass", "say ok"))
	c := api.all()[0]
	system := c.systemText()

	t.Logf("baseline: tools %d + system %d bytes", len(c.Tools), len(system))
	const budget = 14000 // bytes of tool definitions + system prompt, about 3,500 tokens
	if n := len(c.Tools) + len(system); n > budget {
		t.Errorf("baseline is %d bytes (tools %d + system %d), budget %d", n, len(c.Tools), len(system), budget)
	}

	var tools []struct {
		Function struct{ Name, Description string } `json:"function"`
	}
	if err := json.Unmarshal(c.Tools, &tools); err != nil {
		t.Fatal(err)
	}
	var catalogue string
	for _, x := range tools {
		if x.Function.Name == "tool_search" {
			catalogue = x.Function.Description
		}
	}
	// Still discoverable: every on-demand tool is named in the catalogue,
	// and the prompt says how to load one.
	for _, name := range []string{"task", "todowrite", "webfetch", "memory_write", "apply_patch", "thread_spawn", "thread_send", "watch_add", "watch_remove", "bash_output", "write_plan"} {
		if !strings.Contains(catalogue, name) {
			t.Errorf("tool_search does not name %s", name)
		}
	}
	if !strings.Contains(system, "tool_search") {
		t.Error("the prompt does not say how to load a tool")
	}
	// Said once: the prompt does not repeat the catalogue's names.
	for _, name := range []string{"thread_archive", "notebook_edit", "kill_shell", "watch_list"} {
		if strings.Contains(system, name) {
			t.Errorf("the system prompt repeats %s, which tool_search already lists", name)
		}
	}
}

// A tool that is only named can still be loaded and called.
func TestNameOnlyToolLoadsAndRuns(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		switch done := resultsSince(c, at); len(done) {
		case 0:
			return reply{calls: []toolCall{{"tool_search", map[string]any{"query": "select:thread_list"}}}}
		case 1:
			return reply{calls: []toolCall{{"thread_list", map[string]any{}}}}
		default:
			return reply{text: "loaded: " + done[0].text + "\nran: " + done[1].text}
		}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	r := e.runJSON(folder(t), "fake/m1", nil, "--bypass", "list threads")
	mustOK(t, r)
	loaded, ran, _ := strings.Cut(r.Text, "\nran: ")
	if !strings.Contains(loaded, "thread_list") || !strings.Contains(loaded, "List persistent child threads") {
		t.Errorf("tool_search did not return the tool's description: %q", loaded)
	}
	if ran == "" || strings.Contains(strings.ToLower(ran), "unknown tool") || strings.Contains(ran, "not found") {
		t.Errorf("the loaded tool did not run: %q", ran)
	}
	t.Logf("ran: %.200s", ran)
}
