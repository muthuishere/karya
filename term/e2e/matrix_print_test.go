//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMatrixPrint is karya -p / karya ask and the session commands that go
// with them, once per harness.
func TestMatrixPrint(t *testing.T) {
	karyaBin(t) // build once, before the parallel cases
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			t.Parallel()
			api := newFakeAPI(t, "openai", harnessModel(h))
			e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
			dir := folder(t)
			hz := []string{"--harness", h}

			t.Run("json", func(t *testing.T) {
				n := len(api.all())
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "what is 1 + 1")...)
				mustOK(t, r)
				if strings.TrimSpace(r.Text) != "2" || r.Session == "" {
					t.Fatalf("text %q session %q", r.Text, r.Session)
				}
				if got := harnessOf(api.all()[n]); got != h {
					t.Fatalf("the request was built by %s, want %s", got, h)
				}
			})
			var first string // the session the -c and --resume cases go back to
			t.Run("text", func(t *testing.T) {
				so, se, code := e.karya(dir, "fake/m1", "text", nil, append(hz, "what is 1 + 1")...)
				if code != 0 || strings.TrimSpace(so) != "2" {
					t.Fatalf("exit %d stdout %q stderr %q", code, so, se)
				}
				if !strings.Contains(se, "session ") {
					t.Fatalf("stderr does not name the session: %q", se)
				}
				first = strings.TrimSpace(se[strings.LastIndex(se, "session ")+len("session "):])
			})
			t.Run("stream-json", func(t *testing.T) {
				frames, se := e.runStream(dir, "fake/m1", nil, append(hz, "what is 1 + 1")...)
				var text, status string
				last := -1.0
				for _, f := range frames {
					if seq, _ := f["seq"].(float64); seq <= last {
						t.Fatalf("seq not increasing at %v: %v", f, frames)
					} else {
						last = seq
					}
					switch f["kind"] {
					case "text":
						s, _ := f["text"].(string)
						text += s
					case "done":
						status, _ = f["status"].(string)
					}
				}
				if strings.TrimSpace(text) != "2" || status != "ok" {
					t.Fatalf("text %q status %q frames %v stderr %s", text, status, frames, se)
				}
			})
			t.Run("ask-json", func(t *testing.T) {
				so, se, code := e.exe(dir, 60*time.Second, []string{"KARYA_MODEL=fake/m1"}, "", append([]string{"ask", "--json", "--dir", dir}, append(hz, "what is 1 + 1")...)...)
				var out struct {
					Status      string `json:"status"`
					FinalOutput string `json:"final_output"`
				}
				if err := json.Unmarshal([]byte(so), &out); err != nil || code != 0 {
					t.Fatalf("exit %d: %v\nstdout %s\nstderr %s", code, err, so, se)
				}
				if out.Status != "ok" || strings.TrimSpace(out.FinalOutput) != "2" {
					t.Fatalf("%+v", out)
				}
			})
			t.Run("continue", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, "-c", "remember the word kiwi")
				mustOK(t, r)
				r2 := e.runJSON(dir, "fake/m1", nil, "-c", "and again")
				mustOK(t, r2)
				if r2.Session != r.Session {
					t.Fatalf("-c changed session: %s then %s", r.Session, r2.Session)
				}
				if all := api.all(); !strings.Contains(all[len(all)-1].allText(), "remember the word kiwi") {
					t.Fatal("the -c turn did not carry the earlier turn")
				}
			})
			t.Run("resume", func(t *testing.T) {
				if first == "" {
					t.Skip("the text case did not name a session")
				}
				r := e.runJSON(dir, "fake/m1", nil, "--resume", first, "back to the first")
				mustOK(t, r)
				all := api.all()
				last := all[len(all)-1].allText()
				if r.Session != first || strings.Contains(last, "kiwi") {
					t.Fatalf("--resume %s ran in %s (carries kiwi: %v)", first, r.Session, strings.Contains(last, "kiwi"))
				}
			})
			t.Run("rewind-json", func(t *testing.T) {
				so, se, code := e.exe(dir, 60*time.Second, nil, "", "rewind", "--json", "--dir", dir, "--resume", first)
				var out struct {
					OK     bool   `json:"ok"`
					Prompt string `json:"prompt"`
				}
				err := json.Unmarshal([]byte(so), &out)
				if err != nil || code != 0 || !out.OK || out.Prompt != "back to the first" {
					t.Fatalf("exit %d %v %+v\nstdout %s\nstderr %s", code, err, out, so, se)
				}
				// The next turn must not carry the dropped prompt back (freehand
				// also keeps the conversation in its transcript.json).
				r := e.runJSON(dir, "fake/m1", nil, "--resume", first, "after the rewind")
				mustOK(t, r)
				all := api.all()
				if last := all[len(all)-1].allText(); strings.Contains(last, "back to the first") || !strings.Contains(last, "after the rewind") {
					t.Fatalf("the turn after the rewind still carries the dropped prompt (or lacks the new one): %.600s", last)
				}
			})
			t.Run("export", func(t *testing.T) {
				so, se, code := e.exe(dir, 60*time.Second, nil, "", "export", "out.md", "--dir", dir)
				b, err := os.ReadFile(filepath.Join(dir, "out.md"))
				if code != 0 || err != nil || !strings.Contains(string(b), "what is 1 + 1") {
					t.Fatalf("exit %d %v\nstdout %s stderr %s\nfile: %.400s", code, err, so, se, b)
				}
			})
			t.Run("tool/bypass", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "--bypass", "RUN:echo matrix-"+h+" | tee ran.txt")...)
				mustOK(t, r)
				if !strings.Contains(r.Text, "saw:") || !strings.Contains(r.Text, "matrix-"+h) || !exists(filepath.Join(dir, "ran.txt")) {
					t.Fatalf("text %q calls %+v", r.Text, callsOf(r))
				}
			})
			t.Run("tool/default-refuses-write", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "RUN:touch refused.txt")...)
				if exists(filepath.Join(dir, "refused.txt")) {
					t.Fatalf("wrote without approval: %+v", callsOf(r))
				}
				mustOK(t, r)
			})
			t.Run("tool/plan-mode-refuses-write", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "--mode", "plan", "RUN:touch planned.txt")...)
				if exists(filepath.Join(dir, "planned.txt")) {
					t.Fatalf("plan mode wrote a file: %+v", callsOf(r))
				}
				if !strings.Contains(r.Text, "plan mode") {
					t.Fatalf("the refusal does not say plan mode: %q", r.Text)
				}
			})
			t.Run("tool/plan-mode-wins-over-bypass", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "--mode", "plan", "--bypass", "RUN:touch plan-bypass.txt")...)
				// Plan Mode wins: --bypass only skips the prompts for what plan allows.
				if exists(filepath.Join(dir, "plan-bypass.txt")) {
					t.Fatalf("--mode plan --bypass ran a write: calls %+v", callsOf(r))
				}
				if !strings.Contains(r.Text, "plan mode") {
					t.Fatalf("the refusal does not say plan mode: %q", r.Text)
				}
			})
			t.Run("tool/nonzero-exit", func(t *testing.T) {
				r := e.runJSON(dir, "fake/m1", nil, append(hz, "--bypass", "RUN:echo failing-tool; exit 3")...)
				mustOK(t, r)
				if !strings.Contains(r.Text, "saw:") || !strings.Contains(r.Text, "failing-tool") {
					t.Fatalf("the failed command's output did not reach the model: %q", r.Text)
				}
				// The model must be able to tell the command failed: an
				// error result, or the exit status in the output.
				call := findCall(t, r, "failing-tool")
				if !call.IsError && !strings.Contains(r.Text, "3") {
					knownBug(t, "nonzero-exit-invisible", "under %s a command that printed failing-tool and exited 3 came back as a success with no exit status: the model saw %q, tool result %+v", h, r.Text, call)
				}
			})
		})
	}
}
