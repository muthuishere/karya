//go:build tnbridge && !windows

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// End-to-end checks of the freehand harness: the built karya binary against
// a simulated model that works the way freehand asks a model to (bash for
// everything, dropping its own stale output), in both wire styles.

// ---- the simulated model ----------------------------------------------

// isHarnessNote: freehand's per-turn harness note ([harness] ...) or initial
// context block (Environment: cwd ...), neither of which the user typed.
func isHarnessNote(text string) bool {
	s := strings.TrimSpace(text)
	return strings.HasPrefix(s, "[harness]") || strings.HasPrefix(s, "Environment: cwd ")
}

// userTurn is the newest message the user typed and the index it sits at.
func userTurn(c apiCall) (string, int) {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if m := c.Messages[i]; m["role"] == "user" && !isToolResult(m) {
			if text := strings.Join(collectText(m["content"]), "\n"); !isHarnessNote(text) {
				return text, i
			}
		}
	}
	return "", -1
}

// toolResult is one tool result in a request: the call it answers and its text.
type toolResult struct{ id, text string }

// resultsSince is the tool results after message index from, oldest first,
// in either wire style.
func resultsSince(c apiCall, from int) []toolResult {
	var out []toolResult
	for _, m := range c.Messages[from+1:] {
		if m["role"] == "tool" { // OpenAI
			id, _ := m["tool_call_id"].(string)
			out = append(out, toolResult{id, strings.Join(collectText(m["content"]), "\n")})
			continue
		}
		blocks, _ := m["content"].([]any)
		for _, b := range blocks { // Anthropic
			if bm, _ := b.(map[string]any); bm["type"] == "tool_result" {
				id, _ := bm["tool_use_id"].(string)
				out = append(out, toolResult{id, strings.Join(collectText(bm["content"]), "\n")})
			}
		}
	}
	return out
}

func bash(cmd string) reply {
	return reply{calls: []toolCall{{"bash", map[string]any{"command": cmd}}}}
}

// transcriptPathFromSystem extracts the transcript.json path injected into
// freehand's system prompt.
func transcriptPathFromSystem(sys string) string {
	const prefix = "Your context is the file "
	i := strings.Index(sys, prefix)
	if i < 0 {
		return ""
	}
	rest := sys[i+len(prefix):]
	p, _, ok := strings.Cut(rest, ",")
	if !ok {
		return ""
	}
	return strings.TrimSpace(p)
}

// fixerModel is a simulated model given a folder whose check fails. It
// decides each step from what its last command printed, as a model would:
// look and run the check, patch only if it failed, run it again, prune the
// first (large, now stale) output from its own transcript.json via bash, look
// once more, and answer. A later question is answered without tools. It keeps
// no state: a repeated request gets the same reply.
func fixerModel(c apiCall) reply {
	prompt, at := userTurn(c)
	if !strings.Contains(prompt, "fix the failing check") {
		return reply{text: "You asked: " + prompt}
	}
	done := resultsSince(c, at)
	last := ""
	if len(done) > 0 {
		last = done[len(done)-1].text
	}
	switch len(done) {
	case 0:
		return bash("cat notes.txt add.sh; sh test.sh")
	case 1:
		if !strings.Contains(last, "FAIL") {
			return reply{text: "Nothing to fix: the check already passes."}
		}
		return bash(`sed 's/ - / + /' add.sh > add.sh.new && mv add.sh.new add.sh`)
	case 2:
		return bash("sh test.sh")
	case 3:
		if !strings.Contains(last, "PASS") {
			return reply{text: "Still failing after the patch: " + last}
		}
		tp := transcriptPathFromSystem(c.systemText())
		if tp == "" {
			return reply{text: "No transcript path in system prompt"}
		}
		return bash(fmt.Sprintf("sed 's/STALE-NOTES-MARKER/PRUNED-BY-MODEL/g' '%s' > '%s.tmp' && mv '%s.tmp' '%s'", tp, tp, tp, tp))
	case 4:
		return bash("cat add.sh")
	case 5:
		return bash("sh test.sh")
	}
	return reply{text: "Fixed add.sh (it subtracted). The check passes: " + strings.TrimSpace(last)}
}

// brokenFolder is a project whose check fails, with a rules file, a skill
// and a large notes file.
func brokenFolder(t *testing.T) string {
	t.Helper()
	dir := folder(t)
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "Rule FREEHAND-RULE-7: run sh test.sh before you answer.\n")
	writeFile(t, filepath.Join(dir, "add.sh"), "echo $(( $1 - $2 ))\n")
	writeFile(t, filepath.Join(dir, "test.sh"), "[ \"$(sh add.sh 2 3)\" = 5 ] && echo PASS || echo FAIL\n")
	writeFile(t, filepath.Join(dir, "notes.txt"), strings.Repeat("STALE-NOTES-MARKER old design discussion.\n", 60))
	writeFile(t, filepath.Join(dir, ".agents", "skills", "release", "SKILL.md"),
		"---\nname: release\ndescription: how to cut a release\n---\nTag, then push.\n")
	return dir
}

// ---- tests --------------------------------------------------------------

// The whole job, in both wire styles: the model is given exactly bash and
// history and a short prompt that names nothing else; it fixes the check
// through bash; the output it drops is stubbed in later requests; each later
// request carries the meter; and the prompt and tools stay byte-identical
// across turns and a server restart.
func TestFreehandFixesAFailingCheck(t *testing.T) {
	for _, style := range []string{"openai", "anthropic"} {
		t.Run(style, func(t *testing.T) {
			api := newFakeAPI(t, style, fixerModel)
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := brokenFolder(t)
			one := []string{"KARYA_IDLE=120s"} // one server for the first two turns

			r := e.runJSON(dir, "fake/m1", one, "--bypass", "--harness", "freehand", "fix the failing check")
			mustOK(t, r)
			if !strings.Contains(r.Text, "The check passes: PASS") {
				t.Fatalf("answer %q; calls %+v\nstderr: %s", r.Text, callsOf(r), r.stderr)
			}
			cmd := exec.Command("sh", "test.sh")
			cmd.Dir = dir
			if out, _ := cmd.CombinedOutput(); strings.TrimSpace(string(out)) != "PASS" {
				t.Fatalf("the folder's check prints %q after the turn, want PASS", out)
			}
			for _, tc := range r.ToolCalls {
				if tc.IsError || tc.Tool != "bash" {
					t.Fatalf("unexpected tool call %+v", tc)
				}
			}

			turn1 := api.all()
			if len(turn1) != 7 {
				t.Fatalf("%d requests in the first turn, want 7 (six tool steps and the answer)", len(turn1))
			}
			for i, c := range turn1 {
				if names := toolNames(c); !slices.Equal(names, []string{"bash"}) {
					t.Fatalf("request %d offers %v, want exactly [bash]", i, names)
				}
			}

			// The prompt: freehand's text (with transcript path filled in and
			// tn-tool explained), the user's rules, where the skills are;
			// nothing about tools the model does not have.
			sys := turn1[0].systemText()
			if strings.Contains(sys, "{transcript_path}") {
				t.Errorf("the system prompt still contains unsubstituted {transcript_path}:\n%s", sys)
			}
			tp := transcriptPathFromSystem(sys)
			if tp == "" || !strings.HasPrefix(tp, filepath.Join(dir, ".karya", "freehand")) {
				t.Errorf("transcript path %q not under %s", tp, filepath.Join(dir, ".karya", "freehand"))
			}
			for _, want := range []string{"through bash", "tn-tool", "FREEHAND-RULE-7", filepath.Join(dir, ".agents", "skills")} {
				if !strings.Contains(sys, want) {
					t.Errorf("the system prompt lacks %q:\n%s", want, sys)
				}
			}
			for _, not := range []string{"tool_search", "call_tool", "skill_search", "thread_spawn", "sub-agent", "memory_write", "(read, edit, write, grep, glob)"} {
				if strings.Contains(sys, not) {
					t.Errorf("the system prompt mentions %q, which a freehand session does not have", not)
				}
			}
			// First-message context block carries Environment: cwd <dir>.
			if !strings.Contains(turn1[0].allText(), "Environment: cwd "+dir) {
				t.Errorf("first request lacks freehand context block for %s:\n%s", dir, turn1[0].allText())
			}
			// What every request pays before the conversation starts. The
			// standard harness sends about 16,600 bytes here.
			if n := len(turn1[0].Tools) + len(sys); n > 4096 {
				t.Errorf("tools + system prompt are %d bytes, want at most 4096", n)
			}
			sameSystem(t, "the first turn", turn1)

			// The meter note rides in every request after the first.
			for i, c := range turn1[1:] {
				if txt := c.allText(); !strings.Contains(txt, "[harness] turn ") || !strings.Contains(txt, "context") {
					t.Fatalf("request %d does not carry the [harness] meter note:\n%.400s", i+1, txt)
				}
			}
			if _, at := userTurn(turn1[0]); at < 0 || strings.Contains(turn1[0].allText(), "[harness] turn ") {
				t.Fatal("the first request carries a meter note before any usage was reported")
			}

			// The model pruned its first output in transcript.json: later
			// requests carry the edited text and the stale marker is gone.
			_, at := userTurn(turn1[1])
			first := resultsSince(turn1[1], at)[0]
			if !strings.Contains(first.text, "STALE-NOTES-MARKER") {
				t.Fatalf("the first command's output did not reach the model: %q", first.text)
			}
			final := turn1[len(turn1)-1]
			if txt := final.allText(); !strings.Contains(txt, "PRUNED-BY-MODEL") || strings.Contains(txt, "STALE-NOTES-MARKER") {
				t.Fatalf("the edited transcript did not take effect in the last request:\n%.600s", txt)
			}
			if got := resultsSince(final, at); len(got) != 6 {
				t.Fatalf("the last request has %d tool results, want 6", len(got))
			}

			// A second turn in the same session: same tools, same prompt.
			r2 := e.runJSON(dir, "fake/m1", one, "--bypass", "-c", "what changed?")
			mustOK(t, r2)
			if r2.Session != r.Session || !strings.Contains(r2.Text, "You asked: what changed?") {
				t.Fatalf("second turn: session %s (want %s), text %q", r2.Session, r.Session, r2.Text)
			}
			// After a server restart the session is still freehand, keeps its
			// transcript.json on disk, and sends the same prompt.
			e.stopServer(dir)
			if !exists(tp) {
				t.Fatalf("transcript.json was not kept on disk at %s", tp)
			}
			writeFile(t, filepath.Join(dir, "AGENTS.md"), "Rule CHANGED-AFTER-START.\n")
			r3 := e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", "freehand", "-c", "and now?")
			mustOK(t, r3)
			all := api.all()
			if len(all) != 9 {
				t.Fatalf("%d requests after three turns, want 9", len(all))
			}
			sameSystem(t, "across turns and a restart", all)
			for i, c := range all[7:] {
				if names := toolNames(c); !slices.Equal(names, []string{"bash"}) {
					t.Fatalf("later turn %d offers %v, want exactly [bash]", i+2, names)
				}
			}
		})
	}
}

// Without bypass a freehand session asks before bash runs. With nobody to
// ask, the call is refused, the model is told so, and nothing is written.
func TestFreehandAsksBeforeBash(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		if done := resultsSince(c, at); len(done) > 0 {
			return reply{text: "bash answered: " + done[0].text}
		}
		return bash("echo made-it > marker.txt")
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	r := e.runJSON(dir, "fake/m1", nil, "--harness", "freehand", "write the marker")
	if exists(filepath.Join(dir, "marker.txt")) {
		t.Fatalf("bash wrote a file without approval: %+v", callsOf(r))
	}
	if len(r.ToolCalls) != 1 || !r.ToolCalls[0].IsError {
		t.Fatalf("want one refused bash call, got %+v", r.ToolCalls)
	}
	if !strings.Contains(r.Text, "bash answered:") || strings.Contains(r.Text, "made-it") {
		t.Fatalf("the refusal did not reach the model: %q", r.Text)
	}
}

// Plan Mode blocks bash, so a freehand session in Plan Mode is also given
// the read-only file tools and the plan tools: it can investigate and write
// a plan, and still cannot change the folder.
func TestFreehandPlanMode(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		switch done := resultsSince(c, at); len(done) {
		case 0:
			return reply{calls: []toolCall{
				{"bash", map[string]any{"command": "touch forbidden.txt"}},
				{"read", map[string]any{"path": "add.sh"}},
			}}
		case 2:
			return reply{calls: []toolCall{{"write_plan", map[string]any{
				"title": "Fix add", "summary": "add.sh subtracts", "markdown": "## Found\n" + done[1].text}}}}
		case 3:
			return reply{calls: []toolCall{{"exit_plan_mode", map[string]any{}}}}
		}
		return reply{text: "plan written"}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := brokenFolder(t)
	r := e.runJSON(dir, "fake/m1", nil, "--mode", "plan", "--harness", "freehand", "plan the fix")
	mustOK(t, r)

	names := toolNames(api.all()[0])
	slices.Sort(names)
	if want := []string{"bash", "exit_plan_mode", "glob", "grep", "read", "write_plan"}; !slices.Equal(names, want) {
		t.Fatalf("Plan Mode offers %v, want %v", names, want)
	}
	if exists(filepath.Join(dir, "forbidden.txt")) {
		t.Fatal("bash changed the folder in Plan Mode")
	}
	plans, _ := filepath.Glob(filepath.Join(dir, ".karya", "plans", "*.md"))
	if len(plans) != 1 {
		t.Fatalf("want one plan file, got %v (calls %+v)", plans, callsOf(r))
	}
	if b, _ := os.ReadFile(plans[0]); !strings.Contains(string(b), "$1 - $2") {
		t.Fatalf("the plan does not hold what read returned:\n%s", b)
	}
	if !strings.Contains(r.Text, "plan written") {
		t.Fatalf("answer %q", r.Text)
	}
}

// One session can change harness between turns: the tool list follows the
// harness, and the earlier turns' tool calls stay in the conversation.
func TestFreehandSwitchInOneSession(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		prompt, at := userTurn(c)
		if done := resultsSince(c, at); len(done) > 0 {
			return reply{text: fmt.Sprintf("%s -> %s", prompt, strings.TrimSpace(done[0].text))}
		}
		if slices.Contains(toolNames(c), "read") {
			return reply{calls: []toolCall{{"read", map[string]any{"path": "add.sh"}}}}
		}
		return bash("cat test.sh")
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := brokenFolder(t)
	one := []string{"KARYA_IDLE=120s"}

	r1 := e.runJSON(dir, "fake/m1", one, "--bypass", "first")
	mustOK(t, r1)
	r2 := e.runJSON(dir, "fake/m1", one, "--bypass", "-c", "--harness", "freehand", "second")
	mustOK(t, r2)
	r3 := e.runJSON(dir, "fake/m1", one, "--bypass", "-c", "--harness", "standard", "third")
	mustOK(t, r3)
	if r2.Session != r1.Session || r3.Session != r1.Session {
		t.Fatalf("sessions %s %s %s, want one", r1.Session, r2.Session, r3.Session)
	}
	if !strings.Contains(r1.Text, "$1 - $2") || !strings.Contains(r2.Text, "add.sh 2 3") || !strings.Contains(r3.Text, "$1 - $2") {
		t.Fatalf("answers: %q / %q / %q", r1.Text, r2.Text, r3.Text)
	}
	calls := api.all()
	if len(calls) != 6 {
		t.Fatalf("%d requests, want 6", len(calls))
	}
	if n := toolNames(calls[0]); !slices.Contains(n, "read") || !slices.Contains(n, "edit") {
		t.Fatalf("standard turn offers %v", n)
	}
	if n := toolNames(calls[2]); !slices.Equal(n, []string{"bash"}) {
		t.Fatalf("freehand turn offers %v, want exactly [bash]", n)
	}
	if n := toolNames(calls[4]); !slices.Contains(n, "read") || slices.Contains(n, "history") {
		t.Fatalf("back on standard the turn offers %v", n)
	}
	// The freehand turn still sees the standard turn's read and its result.
	if got := resultsSince(calls[2], -1); len(got) != 1 || !strings.Contains(got[0].text, "$1 - $2") {
		t.Fatalf("the freehand turn lost the earlier tool result: %+v", got)
	}
}

// A real terminal UI, a dummy model, and a person who types at the
// permission prompt instead of choosing: the call must not run, and what
// they typed must reach the model as the reason. Checked on the standard
// and the freehand harness; `approve` still runs the call.
func TestTypedAnswerAtPermissionPromptRefuses(t *testing.T) {
	const said = "do not create that file, list the folder instead"
	for _, harness := range []string{"standard", "freehand"} {
		t.Run(harness, func(t *testing.T) {
			api := newFakeAPI(t, "openai", func(c apiCall) reply {
				prompt, at := userTurn(c)
				if done := resultsSince(c, at); len(done) > 0 {
					return reply{text: "MODEL-HEARD " + done[0].text}
				}
				if strings.Contains(prompt, "approved.txt") { // not the prompt's text as a path: Karya may put a reminder in front of it
					return bash("echo made > approved.txt")
				}
				return bash("echo made > typed.txt")
			})
			r := startTUI(t, configJSON(map[string]*fakeAPI{"fake": api}, nil), "fake/m1", "perm", "KARYA_HARNESS="+harness)
			r.waitList("perm") // with extra env startTUI does not wait for the UI itself

			r.must("send", "make typed.txt")
			r.must("wait", "asking", "--timeout", "30s")
			if scr := r.screen(); !strings.Contains(scr, "refuses this call") {
				t.Fatalf("the prompt does not say that typing refuses the call:\n%s", scr)
			}
			r.must("send", said)
			r.must("wait", "idle", "--timeout", "30s")
			if exists(filepath.Join(r.dir, "typed.txt")) {
				t.Fatalf("typed text at the permission prompt ran the command:\n%s", r.screen())
			}
			calls := api.all()
			heard := strings.Join(calls[len(calls)-1].toolOutputs(), "\n")
			if !strings.Contains(heard, "Permission denied") || !strings.Contains(heard, said) {
				t.Fatalf("the model was not told what the user typed: %q", heard)
			}
			if scr := r.screen(); !strings.Contains(scr, "denied") || !strings.Contains(scr, "MODEL-HEARD") {
				t.Fatalf("the screen does not show the refusal and the model's reply:\n%s", scr)
			}

			r.must("send", "make approved.txt")
			r.must("wait", "asking", "--timeout", "30s")
			r.must("approve")
			r.must("wait", "idle", "--timeout", "30s")
			if !exists(filepath.Join(r.dir, "approved.txt")) {
				t.Fatalf("an approved command did not run:\n%s", r.screen())
			}
		})
	}
}
