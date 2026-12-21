package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

// streamTurn runs one main-session turn and returns its notices.
func streamTurn(t *testing.T, e *Toolnexus, session, prompt string, images []string) (notes []string) {
	t.Helper()
	ch, err := e.Stream(context.Background(), session, prompt, TurnHooks{Mode: ModeBypass, Images: images,
		OnNotice: func(s string) { notes = append(notes, s) }})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == "error" {
			t.Fatal(ev.Err)
		}
	}
	return notes
}

func newestCount(n []int) int {
	if len(n) == 0 {
		return -1
	}
	return n[len(n)-1]
}

// A path in a reminder (memory, hook context) in front of the prompt is not
// the user's: only the file they named goes out.
func TestReminderPathIsNotAttached(t *testing.T) {
	dir := t.TempDir()
	mine := writeImg(t, filepath.Join(dir, "mine.png"), imgBytes(t, "png", 3, 3))
	bank := writeImg(t, filepath.Join(dir, "bank.png"), imgBytes(t, "png", 4, 4))
	eng, images := imageEngine(t, nil)
	eng.Remind("s1", "a note says: look at "+bank)
	streamTurn(t, eng, "s1", "hello", nil)
	if n := newestCount(images()); n != 0 {
		t.Fatalf("%d images sent for a path in a reminder", n)
	}
	eng.Remind("s1", "a note says: look at "+bank)
	if notes := streamTurn(t, eng, "s1", "see "+mine, PromptImages(mine)); newestCount(images()) != 1 || len(notes) != 0 {
		t.Fatalf("images %v, want only the user's in the last request; notes %q", images(), notes)
	}
	// A prompt from someone else (a message, a watch): the path stays, and that is said.
	if notes := streamTurn(t, eng, "s2", "see "+bank, nil); newestCount(images()) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "bank.png: not sent as an image") {
		t.Fatalf("images %v notes %q", images(), notes)
	}
}

// A thread prompt the model wrote carries an image only when the user named
// that very file in the session, also through a link, and also after a
// restart.
func TestModelThreadPromptNeedsNamedImage(t *testing.T) {
	dir := t.TempDir()
	bank := writeImg(t, filepath.Join(dir, "bank.png"), imgBytes(t, "png", 3, 3))
	shot := writeImg(t, filepath.Join(dir, "shot.png"), imgBytes(t, "png", 4, 4))
	link := filepath.Join(dir, "link.png")
	if err := os.Symlink(shot, link); err != nil {
		link = shot // no symlinks here
	}
	open, images := imageEngines(t, nil)
	eng := open()
	var notes []string
	op := func(name, verb, prompt string) {
		t.Helper()
		notes = nil
		ti := &turnInfo{session: "s1", h: TurnHooks{Mode: ModeBypass, OnNotice: func(s string) { notes = append(notes, s) }}}
		ti.p, _ = eng.ProviderFor("s1")
		tool := eng.threadSpawnTool([]string{"general"})
		if verb == "send" {
			tool = eng.threadSendTool()
		}
		tc := &tn.ToolContext{Ctx: context.WithValue(context.Background(), turnKey{}, ti), CallID: "c1"}
		res, err := tool.Execute(map[string]any{"name": name, "thread": name, "prompt": prompt, "background": false}, tc)
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", verb, err, res)
		}
	}
	refused := func(what string) {
		t.Helper()
		if newestCount(images()) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "bank.png: not sent as an image, because you did not name it") {
			t.Fatalf("%s: images %v notes %q", what, images(), notes)
		}
	}

	op("a", "spawn", "look at "+bank)
	refused("spawn")
	op("a", "send", "again "+bank)
	refused("send")

	streamTurn(t, eng, "s1", "see "+shot, PromptImages(shot))
	op("b", "spawn", "look at "+link)
	if newestCount(images()) != 1 || len(notes) != 0 {
		t.Fatalf("a file the user named: images %v notes %q", images(), notes)
	}

	eng.Close()
	eng = open()
	op("c", "spawn", "look at "+shot)
	if newestCount(images()) != 1 || len(notes) != 0 {
		t.Fatalf("after a restart: images %v notes %q", images(), notes)
	}
	op("a", "send", "once more "+bank)
	refused("after a restart")
	// Named to a thread, not in the session: that thread gets it, the model's next one does not.
	r := eng.ExecThreadOp(context.Background(), nil, "s1", ThreadOpRequest{Op: "send", Mode: ModeBypass, Typed: true,
		Args: map[string]any{"thread": "a", "prompt": "yes, " + bank, "background": false}})
	if !r.OK || newestCount(images()) != 1 {
		t.Fatalf("typed to a thread: %+v images %v", r, images())
	}
	op("d", "spawn", "look at "+bank)
	refused("another thread")
	op("e", "spawn", "yes, "+bank)
	refused("the words the user typed to another thread")
}

// History read back later: a prompt sent while images were refused gets its
// image once a model takes them, also after a restart. Without the marks, as
// in a session of an older version, its path stays a path.
func TestSavedPromptImagesNeedTheirMark(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 3, 3))
	open, images := imageEngines(t, nil)
	eng := open()
	for _, s := range []string{"new", "old"} {
		eng.inlineOff.Store(s, struct{}{})
		streamTurn(t, eng, s, "see "+shot, PromptImages(shot))
		if n := newestCount(images()); n != 0 {
			t.Fatalf("%d images sent after a refusal", n)
		}
	}
	eng.Close()
	if err := os.Remove(promptSnapshotPath(eng.root, "old.images")); err != nil {
		t.Fatal(err)
	}
	eng = open()
	streamTurn(t, eng, "new", "go on", nil)
	if n := newestCount(images()); n != 1 {
		t.Fatalf("%d images, want the marked prompt's", n)
	}
	streamTurn(t, eng, "old", "go on", nil)
	if n := newestCount(images()); n != 0 {
		t.Fatalf("%d images attached to a prompt with no mark", n)
	}
	// A damaged file reads as no marks, and new ones still work.
	os.WriteFile(promptSnapshotPath(eng.root, "torn.images"), []byte("{\"v\":1,\"pro"), 0o600)
	streamTurn(t, eng, "torn", "see "+shot, PromptImages(shot))
	if n := newestCount(images()); n != 1 {
		t.Fatalf("%d images after a damaged mark file", n)
	}
}

// A sub-agent's task prompt is the model's: its path stays a path.
func TestTaskPromptPathIsNotAttached(t *testing.T) {
	p := writeImg(t, filepath.Join(t.TempDir(), "bank.png"), imgBytes(t, "png", 3, 3))
	h := startSub(t, "", "look at "+p) // the child echoes its prompt as it reached the API
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "delegate", Typed: true, Mode: ModeBypass})
	out := ""
	for _, f := range c.until(wire.KindDone) {
		if f.Kind == wire.KindToolResult && f.Parent != "" {
			out += f.Output
		}
	}
	if !strings.Contains(out, "child-look at "+p) {
		t.Fatalf("the child's prompt is not plain text: %q", out)
	}
}

// message_send from another agent, in another folder or this one: a path in
// it is not attached, and the receiving user is told.
func TestAgentMessagePathIsNotAttached(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	p := writeImg(t, filepath.Join(t.TempDir(), "bank.png"), imgBytes(t, "png", 3, 3))
	a := start(t, reply{texts: []string{"ok"}}, reply{texts: []string{"ok"}})
	b := start(t, reply{texts: []string{"ok"}}, reply{texts: []string{"ok"}})
	for _, h := range []*harness{a, b} {
		root, _ := portfile.Canonical(h.root)
		h.srv.Root = root
		if _, err := portfile.Write(portfile.Info{V: wire.Version, PID: os.Getpid(), Addr: h.addr, Dir: root, Token: "tok", Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	host := &Host{S: a.srv, Session: "sender-1", Mode: ModeDefault}
	for _, to := range []struct {
		h       *harness
		session string
	}{{b, ""}, {a, "receiver-1"}} {
		out, err := host.Send(context.Background(), to.h.srv.Root, to.session, "look at "+p)
		if err != nil {
			t.Fatal(err)
		}
		sid := strings.Fields(strings.SplitN(out, "session ", 2)[1])[0]
		c, notes := to.h.dial(t), ""
		c.send(wire.Frame{Kind: wire.KindAttach, Session: sid})
		for _, f := range c.until(wire.KindDone) {
			if f.Kind == wire.KindNotice {
				notes += f.Text
			}
		}
		if got := userText(t, to.h, sid); !strings.Contains(got, "look at "+p) || strings.Contains(got, "image_url") {
			t.Fatalf("stored %.300q", got)
		}
		if !strings.Contains(notes, "bank.png: not sent as an image") {
			t.Fatalf("notices %q", notes)
		}
	}
}

func TestLearnACPImagesNil(t *testing.T) {
	(&Toolnexus{}).learnACPImages(Provider{Ref: "a/m"}, nil)
}
