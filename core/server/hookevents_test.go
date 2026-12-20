package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/hooks"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/wire"
	"github.com/muthuishere/karya/core/worktree"
)

// recordHooks configures one command hook per event that appends
// "Event<TAB>input-json" to a log. block names events whose hook exits 2.
func recordHooks(t *testing.T, block string, events ...hooks.Event) (fired func(ev hooks.Event) []string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "events.log")
	var parts []string
	for _, ev := range events {
		cmd := fmt.Sprintf(`{ printf '%%s\t' %s; tr -d '\n'; echo; } >> %s`, ev, log)
		if string(ev) == block {
			cmd += "; echo refused-by-hook >&2; exit 2"
		}
		parts = append(parts, fmt.Sprintf(`%q:[{"hooks":[%s]}]`, ev, hookCmd(cmd, "")))
	}
	withHooks(t, `{"hooks":{`+strings.Join(parts, ",")+`}}`)
	return func(ev hooks.Event) []string {
		var out []string
		raw, _ := os.ReadFile(log)
		lines := strings.Split(string(raw), "\n")
		// The last element is "" or a line a hook is still writing (the event
		// name is printed before the input): count only finished lines.
		for _, line := range lines[:len(lines)-1] {
			if name, in, ok := strings.Cut(line, "\t"); ok && name == string(ev) {
				out = append(out, strings.ReplaceAll(in, `": `, `":`))
			}
		}
		return out
	}
}

// waitFired polls for n firings of ev (hooks beside a turn finish on their own time).
func waitFired(t *testing.T, fired func(hooks.Event) []string, ev hooks.Event, n int) []string {
	t.Helper()
	var got []string
	for i := 0; i < 150; i++ {
		if got = fired(ev); len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s fired %d times, want %d: %q", ev, len(got), n, got)
	return nil
}

func wantFields(t *testing.T, ev hooks.Event, input string, fields ...string) {
	t.Helper()
	for _, f := range fields {
		if !strings.Contains(input, f) {
			t.Errorf("%s input lacks %s: %s", ev, f, input)
		}
	}
}

func TestHookEventsAtStartup(t *testing.T) {
	fired := recordHooks(t, "", hooks.Setup, hooks.InstructionsLoaded)
	seedRoot = func(root string) { os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Use tabs.\n"), 0o644) }
	t.Cleanup(func() { seedRoot = nil })
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	wantFields(t, hooks.Setup, waitFired(t, fired, hooks.Setup, 1)[0], `"trigger":"startup"`, h.root)
	in := waitFired(t, fired, hooks.InstructionsLoaded, 1)
	if len(in) != 1 {
		t.Fatalf("InstructionsLoaded fired %d times for one file: %q", len(in), in)
	}
	wantFields(t, hooks.InstructionsLoaded, in[0], `AGENTS.md"`, `"scope":"project"`)
}

func TestHookEventsInATurn(t *testing.T) {
	fired := recordHooks(t, "", hooks.PostToolBatch, hooks.MessageDisplay, hooks.TaskCreated, hooks.TaskCompleted)
	h := start(t, reply{tool: "todowrite", args: `{"todos":[{"id":"1","text":"write the test","completed":true},{"id":"2","text":"ship it","completed":false}]}`},
		reply{texts: []string{"all ", "done"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "plan", Mode: ModeBypass})
	c.until(wire.KindDone)

	created := waitFired(t, fired, hooks.TaskCreated, 2)
	wantFields(t, hooks.TaskCreated, strings.Join(created, "\n"), `"task":"write the test"`, `"task":"ship it"`)
	done := waitFired(t, fired, hooks.TaskCompleted, 1)
	if len(done) != 1 {
		t.Fatalf("TaskCompleted = %q", done)
	}
	wantFields(t, hooks.TaskCompleted, done[0], `"task":"write the test"`)
	// Karya reminds the model once about the open item, and the scripted
	// model then repeats itself: two rounds with a tool call, two with text.
	batch := waitFired(t, fired, hooks.PostToolBatch, 2)
	if len(batch) != 2 { // a round with no tool call is not a batch
		t.Fatalf("PostToolBatch = %q", batch)
	}
	wantFields(t, hooks.PostToolBatch, batch[0], `"tool_name":"todowrite"`, `"tool_use_id"`)
	msg := waitFired(t, fired, hooks.MessageDisplay, 2)
	if len(msg) != 2 {
		t.Fatalf("MessageDisplay = %q", msg)
	}
	wantFields(t, hooks.MessageDisplay, msg[1], `"message":"all done"`, `"final":true`)
	if len(created) != 2 || len(fired(hooks.TaskCompleted)) != 1 { // the repeated list changes nothing
		t.Fatalf("the same list fired task events again: created %q", created)
	}
}

func TestHookPermissionDenied(t *testing.T) {
	fired := recordHooks(t, "", hooks.PermissionDenied)
	h := start(t, reply{tool: "bash", args: `{"command":"echo hi"}`}, reply{texts: []string{"ok"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "run"})
	var ask wire.Frame
	for ask.Kind != wire.KindAsk {
		ask = c.recv()
	}
	c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: "not now"})
	c.until(wire.KindDone)
	in := waitFired(t, fired, hooks.PermissionDenied, 1)
	wantFields(t, hooks.PermissionDenied, in[0], `"tool_name":"bash"`, `echo hi`, `not now`)
}

func TestHookUserPromptExpansion(t *testing.T) {
	for _, block := range []string{"", string(hooks.UserPromptExpansion)} {
		t.Run("block="+block, func(t *testing.T) {
			fired := recordHooks(t, block, hooks.UserPromptExpansion)
			h := startCmd(t, reply{texts: []string{"hello"}}, reply{}, map[string]string{"greet": "Say hello to $ARGUMENTS."})
			c := h.dial(t)
			c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "/greet bob", Mode: ModeBypass})
			frames := c.until(wire.KindDone)
			d := frames[len(frames)-1]
			in := waitFired(t, fired, hooks.UserPromptExpansion, 1)
			wantFields(t, hooks.UserPromptExpansion, in[0], `"command":"greet"`, `"args":"bob"`, `Say hello to bob.`)
			if block == "" && d.Status != wire.StatusOK {
				t.Fatalf("done = %+v", d)
			}
			if block != "" && (d.Status != wire.StatusRejected || !strings.Contains(d.Error, "refused-by-hook")) {
				t.Fatalf("a blocking hook did not refuse the command: %+v", d)
			}
		})
	}
}

func TestHookConfigChange(t *testing.T) {
	fired := recordHooks(t, "", hooks.ConfigChange)
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	c := h.dial(t)
	if f := c.query("hooks", "", "reload"); f.IsError {
		t.Fatalf("reload = %+v", f)
	}
	wantFields(t, hooks.ConfigChange, waitFired(t, fired, hooks.ConfigChange, 1)[0], `"source":"hooks"`)
}

func TestHookFileChanged(t *testing.T) {
	fastWatches(t)
	fired := recordHooks(t, "", hooks.FileChanged)
	h := start(t, reply{texts: []string{"noted"}}, reply{})
	h.srv.Root = h.root
	path := filepath.Join(h.root, "status.txt")
	os.WriteFile(path, []byte("green\n"), 0o600)
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi"})
	d := c.until(wire.KindDone)
	id, err := h.srv.AddWatch(d[len(d)-1].Session, ModeBypass, WatchSpec{Kind: "file", Target: "status.txt", Prompt: "look"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond) // baseline taken
	os.WriteFile(path, []byte("red\n"), 0o600)
	waitTurn(t, c, "[watch "+id+"]")
	wantFields(t, hooks.FileChanged, waitFired(t, fired, hooks.FileChanged, 1)[0], `status.txt"`, `"watch_id":"`+id+`"`)
}

func TestHookWorktreeEvents(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	fired := recordHooks(t, "", hooks.WorktreeCreate, hooks.WorktreeRemove)
	seedRoot = func(root string) {
		for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	t.Cleanup(func() { seedRoot = nil })
	h := start(t, reply{texts: []string{"ok"}}, reply{})
	wt, err := worktree.Create(context.Background(), h.root, "feature-x")
	if err != nil {
		t.Fatal(err)
	}
	wantFields(t, hooks.WorktreeCreate, waitFired(t, fired, hooks.WorktreeCreate, 1)[0], `"name":"feature-x"`)
	if err := wt.Remove(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	wantFields(t, hooks.WorktreeRemove, waitFired(t, fired, hooks.WorktreeRemove, 1)[0], `"name":"feature-x"`, `"worktree_path":"`)
}

func TestHookModelSwitch(t *testing.T) {
	for _, block := range []string{"", string(hooks.PreModelSwitch)} {
		t.Run("block="+block, func(t *testing.T) {
			fired := recordHooks(t, block, hooks.PreModelSwitch, hooks.PostModelSwitch)
			t.Setenv("FAKE_KEY", "fake-local-key")
			h := start(t, reply{texts: []string{"ok"}}, reply{})
			home := t.TempDir()
			os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
			os.WriteFile(providers.GlobalPath(home), []byte(`{"model":"one/m1","provider":{"one":{"baseURL":"http://127.0.0.1:1/v1","key":"env:FAKE_KEY","models":{"m1":{},"m2":{}}}}}`), 0o600)
			reg, err := providers.Load(home, h.root)
			if err != nil {
				t.Fatal(err)
			}
			e := h.srv.engine.(*Toolnexus)
			if err := e.UseRegistry(reg, ""); err != nil {
				t.Fatal(err)
			}
			_, err = e.SetModel("s1", "one/m2")
			wantFields(t, hooks.PreModelSwitch, waitFired(t, fired, hooks.PreModelSwitch, 1)[0], `"from":"one/m1"`, `"to":"one/m2"`)
			if block != "" {
				if err == nil || !strings.Contains(err.Error(), "refused-by-hook") || e.ModelFor("s1") != "one/m1" {
					t.Fatalf("a blocking hook did not stop the switch: err=%v model=%s", err, e.ModelFor("s1"))
				}
				if got := fired(hooks.PostModelSwitch); len(got) != 0 {
					t.Fatalf("PostModelSwitch fired after a refused switch: %q", got)
				}
				return
			}
			if err != nil || e.ModelFor("s1") != "one/m2" {
				t.Fatalf("switch: err=%v model=%s", err, e.ModelFor("s1"))
			}
			wantFields(t, hooks.PostModelSwitch, waitFired(t, fired, hooks.PostModelSwitch, 1)[0], `"from":"one/m1"`, `"to":"one/m2"`)
			// Picking the model already in use is not a switch.
			e.SetModel("s1", "one/m2")
			time.Sleep(100 * time.Millisecond)
			if got := fired(hooks.PreModelSwitch); len(got) != 1 {
				t.Fatalf("PreModelSwitch fired for an unchanged model: %q", got)
			}
		})
	}
}
