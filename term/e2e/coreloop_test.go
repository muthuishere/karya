//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// step returns the next scripted reply for a turn: steps[i] once i tool
// results have come back, then the closing text.
func step(c apiCall, final func(done []toolResult) string, steps ...toolCall) reply {
	_, at := userTurn(c)
	done := resultsSince(c, at)
	if len(done) < len(steps) {
		return reply{calls: []toolCall{steps[len(done)]}}
	}
	return reply{text: final(done)}
}

// The everyday loop on the standard harness: find the file, search it,
// read it, edit it, add a file with a patch, keep a todo list, run the test.
func TestStandardCodingLoop(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		return step(c, func(done []toolResult) string {
			var b strings.Builder
			for i, d := range done {
				b.WriteString("\n" + string(rune('A'+i)) + ": " + d.text)
			}
			return "finished" + b.String()
		},
			toolCall{"glob", map[string]any{"pattern": "*.sh"}},
			toolCall{"grep", map[string]any{"pattern": `\$1 - \$2`}},
			toolCall{"read", map[string]any{"path": "add.sh"}},
			toolCall{"edit", map[string]any{"path": "add.sh", "oldString": "$1 - $2", "newString": "$1 + $2"}},
			toolCall{"tool_search", map[string]any{"query": "select:apply_patch,todowrite"}},
			toolCall{"apply_patch", map[string]any{"patchText": "*** Begin Patch\n*** Add File: CHANGES.md\n+add.sh now adds\n*** End Patch\n"}},
			toolCall{"todowrite", map[string]any{"todos": []any{map[string]any{"id": "1", "text": "fix add.sh", "completed": true}}}},
			toolCall{"bash", map[string]any{"command": "sh test.sh"}},
		)
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := brokenFolder(t)
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "make the test pass")
	mustOK(t, r)
	var names []string
	for _, c := range r.ToolCalls {
		names = append(names, c.Tool)
		if c.IsError {
			t.Errorf("%s failed: %s", c.Tool, c.Output)
		}
	}
	if got, want := strings.Join(names, " "), "glob grep read edit tool_search apply_patch todowrite bash"; got != want {
		t.Fatalf("tool calls = %q, want %q", got, want)
	}
	for _, want := range []string{"A: ", "add.sh", "B: ", "add.sh:1", "C: ", "echo $(( $1 - $2 ))", "H: PASS"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("the model was not shown %q:\n%s", want, r.Text)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "add.sh")); !strings.Contains(string(raw), "$1 + $2") {
		t.Fatalf("add.sh = %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "CHANGES.md")); strings.TrimSpace(string(raw)) != "add.sh now adds" {
		t.Fatalf("CHANGES.md = %q", raw)
	}
}

// On the standard harness an MCP server's tool is found with tool_search
// and then called like any other.
func TestStandardFindsAndCallsAnMCPTool(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		done := resultsSince(c, at)
		switch len(done) {
		case 0:
			return reply{calls: []toolCall{{"tool_search", map[string]any{"query": "lookup ticket"}}}}
		case 1:
			name := ""
			for _, w := range strings.FieldsFunc(done[0].text, func(r rune) bool {
				return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			}) {
				if strings.Contains(w, "lookup_ticket") {
					name = w
					break
				}
			}
			if name == "" {
				return reply{text: "NO-MCP-TOOL-YET"}
			}
			return reply{calls: []toolCall{{name, map[string]any{"id": "T-7"}}}}
		default:
			return reply{text: "tracker: " + done[1].text}
		}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	calls := filepath.Join(t.TempDir(), "mcp-calls.log")
	exe, _ := os.Executable()
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"tracker": map[string]any{
		"command": exe, "env": map[string]string{"KARYA_FAKE": "mcp", "KARYA_FAKE_MCP_LOG": calls}}}})
	writeFile(t, filepath.Join(dir, ".mcp.json"), string(cfg))
	e.vars = append(e.vars, "KARYA_TRUST_PROJECT_MCP=1") // a project server starts only once trusted
	var r result
	for i := 0; i < 40; i++ { // the server connects beside startup
		r = e.runJSON(dir, "fake/m1", nil, "--bypass", "look up T-7")
		if !strings.Contains(r.Text, "NO-MCP-TOOL-YET") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	mustOK(t, r)
	if !strings.Contains(r.Text, "ticket T-7: the widget must be blue") {
		t.Fatalf("the MCP answer did not reach the model: %q", r.Text)
	}
	if raw, _ := os.ReadFile(calls); strings.TrimSpace(string(raw)) != "lookup_ticket T-7" {
		t.Fatalf("MCP server calls = %q", raw)
	}
}

// A skill is found by keyword and its instructions are loaded on request.
func TestSkillIsFoundAndLoaded(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		return step(c, func(done []toolResult) string { return "search: " + done[0].text + "\nskill: " + done[1].text },
			toolCall{"skill_search", map[string]any{"query": "release"}},
			toolCall{"skill", map[string]any{"name": "release"}})
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, ".agents", "skills", "release", "SKILL.md"),
		"---\nname: release\ndescription: How to cut a release of this project.\n---\nRun `make ship` and then tag. RELEASE-SKILL-BODY-31\n")
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "cut a release")
	mustOK(t, r)
	search, body, _ := strings.Cut(r.Text, "\nskill: ")
	if !strings.Contains(search, "release") || !strings.Contains(search, "How to cut a release") {
		t.Errorf("skill_search = %q", search)
	}
	if !strings.Contains(body, "RELEASE-SKILL-BODY-31") {
		t.Errorf("skill did not return the instructions: %q", body)
	}
}

// Sessions from the command line: resume one by id, then take the last
// prompt back with karya rewind.
func TestResumeByIDAndRewind(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		var prompts []string
		for _, m := range c.Messages {
			if s, _ := m["content"].(string); m["role"] == "user" && strings.Contains(s, "REMEMBER-") {
				prompts = append(prompts, s[strings.Index(s, "REMEMBER-"):])
			}
		}
		return reply{text: "I see: " + strings.Join(prompts, " | ")}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	first := e.runJSON(dir, "fake/m1", nil, "REMEMBER-ONE")
	mustOK(t, first)
	other := e.runJSON(dir, "fake/m1", nil, "REMEMBER-OTHER") // a newer session, so -c would pick the wrong one
	mustOK(t, other)
	second := e.runJSON(dir, "fake/m1", nil, "--resume", first.Session, "REMEMBER-TWO")
	mustOK(t, second)
	if second.Session != first.Session || second.Text != "I see: REMEMBER-ONE | REMEMBER-TWO" {
		t.Fatalf("--resume: session %s (want %s), text %q", second.Session, first.Session, second.Text)
	}

	cmd := exec.Command(e.bin, "rewind", "--dir", dir, "--resume", first.Session, "--json")
	cmd.Env = append([]string{}, e.vars...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("karya rewind: %v\n%s", err, out)
	}
	var rw struct {
		OK     bool
		Prompt string
	}
	if json.Unmarshal(out, &rw) != nil || !rw.OK || rw.Prompt != "REMEMBER-TWO" {
		t.Fatalf("karya rewind --json = %s", out)
	}
	third := e.runJSON(dir, "fake/m1", nil, "--resume", first.Session, "REMEMBER-THREE")
	mustOK(t, third)
	if third.Text != "I see: REMEMBER-ONE | REMEMBER-THREE" {
		t.Fatalf("after rewind the model saw %q", third.Text)
	}
}

// karya -p as a script uses it: plain text out, a model picked by flag,
// and a limit on how long a turn may go on.
func TestPrintModeTextModelAndMaxTurns(t *testing.T) {
	var models []string
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		var body struct{ Model string }
		json.Unmarshal(c.Raw, &body)
		models = append(models, body.Model)
		if u, _ := userTurn(c); strings.Contains(u, "loop forever") {
			return bash("echo again")
		}
		return reply{text: "plain answer"}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	so, se, code := e.karya(dir, "fake/m1", "text", nil, "--model", "fake/m2", "say it")
	if code != 0 || strings.TrimSpace(so) != "plain answer" {
		t.Fatalf("text output = %q (exit %d)\n%s", so, code, se)
	}
	if len(models) == 0 || models[len(models)-1] != "m2" {
		t.Fatalf("--model fake/m2 sent model %v", models)
	}
	n := len(api.all())
	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--max-turns", "3", "loop forever")
	if calls := len(api.all()) - n; calls != 3 || !strings.Contains(r.Text, "Stopped after 3 steps") {
		t.Fatalf("--max-turns 3: %d model calls, text %q", calls, r.Text)
	}
}
