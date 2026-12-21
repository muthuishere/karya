package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

// Helpers shared by the tests of every platform.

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

// exe runs `karya args...` in dir with the env's variables plus extra,
// bounded by limit. Exit code -1 means it was killed at the limit.
func (e *env) exe(dir string, limit time.Duration, extra []string, stdin string, args ...string) (string, string, int) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.bin, args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.vars...), extra...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	if ctx.Err() != nil {
		code = -1
	} else if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatalf("karya %v: %v", args, err)
	}
	return so.String(), se.String(), code
}

// serverPID is the pid in the folder's portfile (0 if none).
func (e *env) serverPID(dir string) int {
	portMu.Lock()
	defer portMu.Unlock()
	old, had := os.LookupEnv("KARYA_RUNTIME_DIR")
	os.Setenv("KARYA_RUNTIME_DIR", e.runtime)
	info, _, err := portfile.Read(dir)
	if had {
		os.Setenv("KARYA_RUNTIME_DIR", old)
	} else {
		os.Unsetenv("KARYA_RUNTIME_DIR")
	}
	if err != nil {
		return 0
	}
	return info.PID
}

// echoThenDone runs calls on the user's message and says "done." after.
func echoThenDone(calls ...toolCall) func(apiCall) reply {
	return func(c apiCall) reply {
		if c.afterTool() {
			return reply{text: "done."}
		}
		return reply{calls: calls}
	}
}

// harnesses are the ones this platform runs: freehand needs a POSIX shell and
// named pipes (TestFreehandOnWindows covers its refusal).
var harnesses = func() []string {
	if runtime.GOOS == "windows" {
		return []string{"standard", "codemode"}
	}
	return []string{"standard", "freehand", "codemode"}
}()

// tempDir is t.TempDir for folders a Karya server works in. The server lives
// on for KARYA_IDLE after its last client, and Windows does not remove a file
// that is open (its log), so the removal waits for the server to end.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", strings.Map(func(r rune) rune {
		if strings.ContainsRune("/\\:*?\"<>|", r) {
			return '-'
		}
		return r
	}, t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err := os.RemoveAll(dir)
		for deadline := time.Now().Add(20 * time.Second); err != nil && time.Now().Before(deadline); err = os.RemoveAll(dir) {
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Error("cleanup:", err)
		}
	})
	return dir
}

// removeVictim deletes victim.txt; the hooks of these tests block it.
var removeVictim = func() string {
	if runtime.GOOS == "windows" {
		return "del victim.txt"
	}
	return "rm -f victim.txt"
}()

// hookCommand is a command hook, for the shell Karya runs hooks in, that runs
// this test binary as fakeHook.
func hookCommand(args ...string) string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	s := "'" + exe + "' fake-hook"
	if runtime.GOOS == "windows" {
		s = "& " + s
	}
	for _, a := range args {
		s += " '" + a + "'"
	}
	return s
}

// fakeHook is what a user's hook program does: "record LOG EVENT" adds
// "EVENT tool_name" to a log, blocks removeVictim before it runs, and adds
// context to a prompt; "guard" only blocks; "mark FILE" makes FILE and adds
// context.
func fakeHook(mode string, args []string) {
	var in struct {
		Tool  string `json:"tool_name"`
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	json.NewDecoder(os.Stdin).Decode(&in)
	event := "PreToolUse"
	switch mode {
	case "record":
		event = args[1]
		f, err := os.OpenFile(args[0], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintf(f, "%s %s\n", event, in.Tool)
		f.Close()
		if event == "UserPromptSubmit" {
			fmt.Println("HOOK-CTX-4410")
		}
	case "mark":
		if err := os.WriteFile(args[0], nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("HOOK-CTX-7731")
		os.Exit(0)
	}
	if event == "PreToolUse" && strings.Contains(in.Input.Command, removeVictim) {
		fmt.Fprintln(os.Stderr, "rm is not allowed here")
		os.Exit(2)
	}
	os.Exit(0)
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
