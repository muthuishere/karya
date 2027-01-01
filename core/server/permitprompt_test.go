package server

import (
	"strings"
	"testing"
)

func TestAllowPromptReadsAsText(t *testing.T) {
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"bash", map[string]any{"command": `ls -la "a b"`}, `Allow bash? ls -la "a b"`},
		{"bash", map[string]any{"command": "sleep 9", "run_in_background": true}, `Allow bash? sleep 9  {"run_in_background":true}`},
		{"edit", map[string]any{"path": "a.go", "oldString": "x", "newString": "y"}, `Allow edit? a.go  {"newString":"y","oldString":"x"}`},
		{"probe", map[string]any{"n": 1}, `Allow probe {"n":1}?`},
		{"bash", map[string]any{"command": "ls\nrm x\x1b[2K\u202e"}, `Allow bash? ls\nrm x\u001b[2K\u202e`},
	} {
		if got := allowPrompt(c.tool, c.args); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
	if got := allowPrompt("bash", map[string]any{"command": strings.Repeat("x", 5000)}); len(got) > 1100 || !strings.Contains(got, "…") {
		t.Errorf("a cut command does not say so: %d bytes", len(got))
	}
}
