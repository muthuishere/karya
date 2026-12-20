//go:build !windows

package e2e

import (
	"slices"
	"strings"
	"testing"
)

// A sub-agent starts with only the prompt the main agent wrote. When that
// prompt leaves something out, it can look the conversation up itself with
// session_context instead of guessing or coming back empty-handed.
func TestSubagentReadsTheSessionContextOnDemand(t *testing.T) {
	const secret = "BLUE-HERON-77"
	var childTools, mainTools []string
	var overview, found string
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		done := resultsSince(c, at)
		if strings.Contains(c.systemText(), "Karya sub-agent") {
			childTools = toolNames(c)
			switch len(done) {
			case 0: // nothing in my prompt says what the hint is: look at the conversation
				return reply{calls: []toolCall{{"session_context", map[string]any{}}}}
			case 1:
				overview = done[0].text
				return reply{calls: []toolCall{{"session_context", map[string]any{"query": "hint"}}}}
			default:
				found = done[1].text
				if i := strings.Index(found, "BLUE-"); i >= 0 {
					return reply{text: "the hint is " + found[i:i+len(secret)]}
				}
				return reply{text: "I could not find the hint"}
			}
		}
		mainTools = toolNames(c)
		switch len(done) {
		case 0:
			return reply{calls: []toolCall{{"tool_search", map[string]any{"query": "select:task"}}}}
		case 1: // a careless hand-off: the prompt does not carry the hint
			return reply{calls: []toolCall{{"task", map[string]any{"prompt": "Report the hint the user gave."}}}}
		default:
			return reply{text: "sub-agent says: " + done[1].text}
		}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	r := e.runJSON(folder(t), "fake/m1", nil, "--bypass", "The deploy hint is "+secret+". Have a sub-agent report it back.")
	mustOK(t, r)
	if !strings.Contains(r.Text, "the hint is "+secret) {
		t.Fatalf("the sub-agent did not get the hint from the session: %q\noverview: %q\nquery: %q", r.Text, overview, found)
	}
	if !slices.Contains(childTools, "session_context") {
		t.Fatalf("sub-agent tools = %v", childTools)
	}
	if slices.Contains(mainTools, "session_context") {
		t.Fatalf("the main agent was offered session_context: %v", mainTools)
	}
	// No arguments: the user's request and the latest messages, numbered.
	if !strings.Contains(overview, secret) || !strings.Contains(overview, "#1 [user]") {
		t.Fatalf("overview = %q", overview)
	}
	// query: only the messages that match.
	if !strings.Contains(found, secret) || strings.Contains(found, "tool_search") {
		t.Fatalf("query result = %q", found)
	}
}
