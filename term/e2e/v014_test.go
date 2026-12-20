//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestV014HarnessesStandardFreehandCodeMode drives the real karya binary across
// all three harnesses (standard, freehand, codemode) against a fake OpenAI API.
func TestV014HarnessesStandardFreehandCodeMode(t *testing.T) {
	for _, harness := range []string{"standard", "freehand", "codemode"} {
		t.Run(harness, func(t *testing.T) {
			api := newFakeAPI(t, "openai", func(c apiCall) reply {
				return reply{text: "ok-" + harness}
			})
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", harness, "say ok")
			mustOK(t, r)
			if !strings.Contains(r.Text, "ok-"+harness) {
				t.Fatalf("harness=%s answer=%q, want ok-%s", harness, r.Text, harness)
			}
		})
	}
}

// toolNames is the names in a request's tools array, in either wire style.
func toolNames(c apiCall) []string {
	var tools []struct {
		Name     string `json:"name"` // Anthropic
		Function struct {
			Name string `json:"name"`
		} `json:"function"` // OpenAI
	}
	json.Unmarshal(c.Tools, &tools)
	var out []string
	for _, tl := range tools {
		out = append(out, tl.Name+tl.Function.Name)
	}
	return out
}

// TestHarnessesRunToolsInTheRealBinary: under freehand and codemode the real
// karya binary offers the model that harness's own tools, runs the tool call
// the model makes, hands the output back, and still asks before a write when
// the turn is not in bypass mode.
func TestHarnessesRunToolsInTheRealBinary(t *testing.T) {
	cases := []struct {
		harness string
		call    toolCall // writes marker.txt and prints <harness>-e2e
		offered []string // tools the model must be offered
		hidden  []string // tools the model must not be offered
	}{
		{
			harness: "freehand",
			call:    toolCall{"bash", map[string]any{"command": "echo freehand-e2e | tee marker.txt"}},
			offered: []string{"bash"}, // other tools are reached from bash through tn-tool
			hidden:  []string{"history", "edit", "write", "call_tool", "REPL", "task", "thread_spawn", "skill"},
		},
		{
			harness: "codemode",
			call: toolCall{"REPL", map[string]any{"code": "await tools.write({path: 'marker.txt', content: 'x'});\n" +
				"const out = await $`echo codemode-e2e`;\nout"}},
			offered: []string{"REPL", "Poll"},
			hidden:  []string{"bash", "edit", "write", "call_tool"},
		},
	}
	for _, tc := range cases {
		script := func(c apiCall) reply {
			// Not afterTool(): freehand ends each later request with its meter line.
			if outs := c.toolOutputs(); len(outs) > 0 {
				return reply{text: "model saw: " + strings.Join(outs, "\n")}
			}
			return reply{calls: []toolCall{tc.call}}
		}
		t.Run(tc.harness+"/bypass runs the call", func(t *testing.T) {
			api := newFakeAPI(t, "openai", script)
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", tc.harness, "go")
			mustOK(t, r)

			names := toolNames(api.all()[0])
			for _, n := range tc.offered {
				if !slices.Contains(names, n) {
					t.Errorf("%s did not offer %q; offered %v", tc.harness, n, names)
				}
			}
			for _, n := range tc.hidden {
				if slices.Contains(names, n) {
					t.Errorf("%s offered %q; offered %v", tc.harness, n, names)
				}
			}
			if !strings.Contains(r.Text, "model saw:") || !strings.Contains(r.Text, tc.harness+"-e2e") {
				t.Fatalf("the tool output did not reach the model: text %q, calls %+v\nstderr: %s", r.Text, callsOf(r), r.stderr)
			}
			if !exists(filepath.Join(dir, "marker.txt")) {
				t.Fatalf("the call did not run in the folder: calls %+v", callsOf(r))
			}
		})
		t.Run(tc.harness+"/default mode refuses the write", func(t *testing.T) {
			api := newFakeAPI(t, "openai", script)
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			r := e.runJSON(dir, "fake/m1", nil, "--harness", tc.harness, "go")
			if exists(filepath.Join(dir, "marker.txt")) {
				t.Fatalf("%s wrote a file without approval: calls %+v", tc.harness, callsOf(r))
			}
		})
	}
}

// TestV014PlanModeReadOnlyGateAndWritePlan verifies that `karya -p --mode plan`
// blocks mutating writes outside plan targets, allows write_plan to
// .karya/plans/<session>.md, and completes exit_plan_mode headlessly.
func TestV014PlanModeReadOnlyGateAndWritePlan(t *testing.T) {
	step := 0
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		step++
		switch step {
		case 1:
			return reply{calls: []toolCall{
				{name: "write", args: map[string]any{"path": "forbidden.txt", "content": "nope"}},
				{name: "write_plan", args: map[string]any{
					"title":    "Release Plan",
					"summary":  "Ship v0.1.4 cleanly",
					"markdown": "## Steps\n1. Verify E2E\n2. Release",
				}},
			}}
		case 2:
			return reply{calls: []toolCall{
				{name: "exit_plan_mode", args: map[string]any{}},
			}}
		default:
			return reply{text: "plan complete"}
		}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)

	r := e.runJSON(dir, "fake/m1", nil, "--mode", "plan", "plan the release")
	mustOK(t, r)
	if exists(filepath.Join(dir, "forbidden.txt")) {
		t.Fatal("Plan Mode allowed write to forbidden.txt")
	}
	plans, err := filepath.Glob(filepath.Join(dir, ".karya", "plans", "*.md"))
	if err != nil || len(plans) == 0 {
		t.Fatalf("expected plan file under .karya/plans/*.md, err=%v", err)
	}
	b, err := os.ReadFile(plans[0])
	if err != nil || !strings.Contains(string(b), "# Release Plan") {
		t.Fatalf("plan file content unexpected: %v %q", err, string(b))
	}
	if !strings.Contains(r.Text, "plan complete") {
		t.Fatalf("answer=%q, want plan complete", r.Text)
	}
}

// TestV014ContextDietReReadDedupe verifies that KARYA_INPUT_COMPRESS=on dedupes
// an unchanged second read of the same file in the real binary.
func TestV014ContextDietReReadDedupe(t *testing.T) {
	step := 0
	var secondToolOut string
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		step++
		switch step {
		case 1:
			return reply{calls: []toolCall{
				{name: "read", args: map[string]any{"file_path": "notes.txt"}},
			}}
		case 2:
			return reply{calls: []toolCall{
				{name: "read", args: map[string]any{"file_path": "notes.txt"}},
			}}
		default:
			if len(c.Messages) > 0 {
				last := c.Messages[len(c.Messages)-1]
				secondToolOut, _ = last["content"].(string)
			}
			return reply{text: "deduped ok"}
		}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, "notes.txt"), strings.Repeat("important line of code\n", 30))

	r := e.runJSON(dir, "fake/m1", []string{"KARYA_INPUT_COMPRESS=on"}, "--bypass", "read notes twice")
	mustOK(t, r)
	if !strings.Contains(secondToolOut, "unchanged re-read of notes.txt") {
		t.Fatalf("expected deduped second read in tool result, got:\n%s", secondToolOut)
	}
}
