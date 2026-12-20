//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The lifecycle hooks a user configures once must behave the same whichever
// harness the session runs on. Each harness runs the same job against a
// dummy model, with the same hooks: one that records every event, one that
// adds context to the prompt, and one that blocks `rm`.

// shellStep is "run this shell command" in the harness's own tool.
func shellStep(c apiCall, cmd string) reply {
	for _, n := range toolNames(c) {
		if n == "REPL" { // Code Mode: tools are called from a script
			return reply{calls: []toolCall{{"REPL", map[string]any{"code": "await $`sh -c ${" + fmt.Sprintf("%q", cmd) + "}`"}}}}
		}
	}
	return bash(cmd)
}

func TestHooksBehaveTheSameOnEveryHarness(t *testing.T) {
	for _, harness := range []string{"standard", "freehand", "codemode"} {
		t.Run(harness, func(t *testing.T) {
			api := newFakeAPI(t, "openai", func(c apiCall) reply {
				_, at := userTurn(c)
				switch done := resultsSince(c, at); len(done) {
				case 0:
					return shellStep(c, "echo step-one")
				case 1:
					return shellStep(c, "rm -f victim.txt")
				case 2:
					return shellStep(c, "echo about-to-fail; exit 3")
				default:
					return reply{text: "finished: " + done[1].text + " | " + done[2].text}
				}
			})
			home := t.TempDir()
			log := filepath.Join(home, "events.log")
			rec := filepath.Join(home, "record.sh")
			// record.sh EVENT: append "EVENT tool_name"; block a shell `rm`.
			writeFile(t, rec, `#!/bin/sh
input=$(cat)
tool=$(printf '%s' "$input" | tr -d '\n' | sed -n 's/.*"tool_name": *"\([^"]*\)".*/\1/p')
echo "$1 $tool" >> `+log+`
if [ "$1" = PreToolUse ]; then case "$input" in *'rm -f victim'*) echo 'rm is not allowed here' >&2; exit 2;; esac; fi
if [ "$1" = UserPromptSubmit ]; then echo HOOK-CTX-4410; fi
exit 0
`)
			cfg := map[string]any{}
			for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop", "PostToolBatch", "MessageDisplay"} {
				cfg[ev] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": fmt.Sprintf("sh %q %s", rec, ev)}}}}
			}
			cfg["PreToolUse"] = append(cfg["PreToolUse"].([]any), map[string]any{"matcher": "Bash",
				"hooks": []any{map[string]any{"type": "command", "command": fmt.Sprintf("sh %q MatchedBash", rec)}}})
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, map[string]any{"hooks": cfg}))
			dir := folder(t)
			writeFile(t, filepath.Join(dir, "victim.txt"), "keep me")

			r := e.runJSON(dir, "fake/m1", nil, "--bypass", "--harness", harness, "tidy up")
			mustOK(t, r)
			raw, _ := os.ReadFile(log)
			count := func(line string) (n int) {
				for _, l := range strings.Split(string(raw), "\n") {
					if l == line {
						n++
					}
				}
				return n
			}
			for line, want := range map[string]int{
				"SessionStart ":           1,
				"UserPromptSubmit ":       1,
				"Stop ":                   1,
				"PostToolUse bash":        1, // echo step-one
				"PostToolUseFailure bash": 1, // exit 3
			} {
				if got := count(line); got != want {
					t.Errorf("%q fired %d times, want %d", line, got, want)
				}
			}
			// The shell call is seen by a hook with no matcher and by one
			// matching "Bash", at least for the two commands that ran.
			if count("PreToolUse bash") < 2 || count("MatchedBash bash") != count("PreToolUse bash") {
				t.Errorf("PreToolUse bash fired %d times, its Bash-matcher twin %d", count("PreToolUse bash"), count("MatchedBash bash"))
			}
			// Every round that ran a tool ends with a batch; the answer is displayed once.
			batches := strings.Count("\n"+string(raw), "\nPostToolBatch ") // the line also names a tool of the batch
			if batches < 2 || count("MessageDisplay ") != 1 {
				t.Errorf("PostToolBatch fired %d times (want 2 or more), MessageDisplay %d (want 1)", batches, count("MessageDisplay "))
			}
			if t.Failed() {
				t.Logf("events:\n%s", raw)
			}
			// The blocking hook stopped rm and the model was told why.
			if !exists(filepath.Join(dir, "victim.txt")) {
				t.Fatal("rm ran despite the PreToolUse hook")
			}
			if !strings.Contains(r.Text, "rm is not allowed here") {
				t.Fatalf("the hook's reason did not reach the model: %q", r.Text)
			}
			// The failed command is an error to the user and the model alike.
			if last := r.ToolCalls[len(r.ToolCalls)-1]; !last.IsError || !strings.Contains(r.Text, "about-to-fail") {
				t.Fatalf("the failed command is not shown as failed: %+v / %q", last, r.Text)
			}
			// UserPromptSubmit's output rides with the prompt, as Karya's note.
			first, _ := userTurn(api.all()[0])
			if open, at := strings.Index(first, "<system-reminder>"), strings.Index(first, "HOOK-CTX-4410"); open < 0 || at < open || !strings.Contains(first, "tidy up") {
				t.Fatalf("the UserPromptSubmit context did not reach the model with the prompt: %q", first)
			}
		})
	}
}
