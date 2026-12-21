package server

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
	// The same words from the model, in that very thread: only the user's message has the image.
	op("a", "send", "yes, "+bank)
	if newestCount(images()) != 1 || len(notes) != 1 || !strings.Contains(notes[0], "bank.png: not sent as an image") {
		t.Fatalf("the user's words sent again by the model: images %v notes %q", images(), notes)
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
	if err := os.Remove(imageMarksPath(eng.root, "old")); err != nil {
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
	os.WriteFile(imageMarksPath(eng.root, "torn"), []byte("{\"v\":1,\"pro"), 0o600)
	streamTurn(t, eng, "torn", "see "+shot, PromptImages(shot))
	if n := newestCount(images()); n != 1 {
		t.Fatalf("%d images after a damaged mark file", n)
	}
}

// withImage tells, for each message of session's history that says prompt,
// whether a request carries it with an image.
func withImage(t *testing.T, e *Toolnexus, session, prompt string) (out []bool) {
	t.Helper()
	hist, err := e.store.Get(session)
	if err != nil {
		t.Fatal(err)
	}
	if ov, _ := e.inlineImages(session, false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: hist}, nil); ov != nil {
		hist = ov.Messages
	}
	for _, m := range hist {
		if mm, _ := m.(map[string]any); mm["role"] == "user" && promptText(mm) == prompt {
			blocks, _ := mm["content"].([]any)
			out = append(out, len(blocks) > 1)
		}
	}
	return out
}

// The same words, once from the user and once from someone else (a watch, an
// agent, the model): only the user's message gets the image, whichever came
// first, also when it can be attached only later and after a restart.
func TestSameTextFromSomeoneElse(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 3, 3))
	text := "see " + shot
	for _, userFirst := range []bool{true, false} {
		for _, refused := range []bool{true, false} {
			for _, restart := range []bool{true, false} {
				open, images := imageEngines(t, nil)
				eng := open()
				if refused { // the images wait until a model that takes them is picked
					eng.inlineOff.Store("s", struct{}{})
				}
				for _, user := range []bool{userFirst, !userFirst} {
					var files []string
					if user {
						files = PromptImages(shot)
					}
					notes := streamTurn(t, eng, "s", text, files)
					if said := strings.Contains(strings.Join(notes, " "), "you did not name it"); said == user {
						t.Fatalf("user %v: notes %q", user, notes)
					}
				}
				if restart {
					eng.Close()
					eng = open()
				}
				eng.inlineOff.Delete("s")
				streamTurn(t, eng, "s", "go on", nil)
				if got := withImage(t, eng, "s", text); newestCount(images()) != 1 || len(got) != 2 || got[0] != userFirst || got[1] == userFirst {
					t.Errorf("user first %v, refused %v, restart %v: images %v, by message %v", userFirst, refused, restart, images(), got)
				}
			}
		}
	}
}

// After /rewind the words are free again: sent by someone else, they get
// nothing. A prompt the rewind kept still gets its image.
func TestRewindEndsAnImageMark(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 3, 3))
	text := "see " + shot
	eng, images := imageEngine(t, nil)
	streamTurn(t, eng, "gone", text, PromptImages(shot))
	if _, err := eng.Rewind("gone", 1); err != nil {
		t.Fatal(err)
	}
	if notes := streamTurn(t, eng, "gone", text, nil); newestCount(images()) != 0 || len(notes) != 1 {
		t.Fatalf("images %v notes %q", images(), notes)
	}
	eng.inlineOff.Store("kept", struct{}{})
	streamTurn(t, eng, "kept", text, PromptImages(shot))
	streamTurn(t, eng, "kept", text, nil)
	if _, err := eng.Rewind("kept", 1); err != nil {
		t.Fatal(err)
	}
	eng.inlineOff.Delete("kept")
	streamTurn(t, eng, "kept", "go on", nil)
	if got := withImage(t, eng, "kept", text); newestCount(images()) != 1 || len(got) != 1 || !got[0] {
		t.Fatalf("the user's prompt lost its image: %v", got)
	}
}

// A prompt sent to a CLI gets its image when an API model is picked later,
// and the CLI's next turn still has it in its history.
func TestCLIPromptKeepsItsMark(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	shot := writeImg(t, filepath.Join(dir, "shot.png"), imgBytes(t, "png", 3, 3))
	text, saw := "see "+shot, filepath.Join(dir, "saw.json")
	eng, images := imageEngine(t, nil)
	run := func(p Provider, files []string) {
		t.Helper()
		eng.markImages("s", text, files)
		for ev := range eng.runExec(context.Background(), "s", text, p, TurnHooks{Mode: ModeBypass}) {
			if ev.Type == "error" {
				t.Fatal(ev.Err)
			}
		}
	}
	run(Provider{Exec: []string{"sh", "-c", "cat >/dev/null; echo hi"}, ExecText: true}, PromptImages(shot))
	run(Provider{Exec: []string{"sh", "-c", `read -r l; printf '%s' "$l" >'` + saw + `'; echo '{"type":"done"}'`}}, nil)
	var in execTurn
	if b, err := os.ReadFile(saw); err != nil || json.Unmarshal(b, &in) != nil || len(in.History) != 2 || in.History[0].Content != text {
		t.Fatalf("the CLI's history: %+v %v", in.History, err)
	}
	streamTurn(t, eng, "s", "go on", nil)
	if got := withImage(t, eng, "s", text); newestCount(images()) != 1 || len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("images %v, by message %v", images(), got)
	}
}

// Repairing a history keeps a plain string plain: as a text block it would
// read as a prompt that may carry images. A fork made during the turn copies
// the prompt with its mark.
func TestOnlyTheUsersPromptIsStamped(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 3, 3))
	text := "see " + shot
	eng, _ := imageEngine(t, nil)
	named(eng, "s", text)
	eng.markImages("s", text, nil) // now someone else sends it
	ov := eng.guardHistory("s", tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: []any{
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "gone", "content": "x"}}},
		map[string]any{"role": "user", "content": text},
	}}, nil)
	if ov == nil || len(ov.Messages) != 1 {
		t.Fatalf("not repaired: %+v", ov)
	}
	if _, n := eng.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{}, ov); n != 0 {
		t.Fatalf("%d images attached to a repaired plain prompt", n)
	}

	named(eng, "s", text)
	live := []any{map[string]any{"role": "user", "content": text}, map[string]any{"role": "assistant", "content": "ok"}}
	ti := &turnInfo{session: "s"}
	ti.live.Store(&live)
	key := threadStoreKey("s", "t1")
	eng.copyForkHistory("s", key, ti)
	hist, err := eng.store.Get(key)
	if _, n := eng.inlineImages(key, false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: hist}, nil); err != nil || n != 1 {
		t.Fatalf("a fork got %d images of the user's prompt (%v)", n, err)
	}
}

// Sessions "s1" and "s1.images": neither one's marks are the other's pinned
// prompt.
func TestImageMarksDoNotClashWithASession(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 3, 3))
	eng, _ := imageEngine(t, nil)
	streamTurn(t, eng, "s1.images", "hello", nil)
	pinned, err := os.ReadFile(promptSnapshotPath(eng.root, "s1.images"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"s1", "images"} {
		streamTurn(t, eng, s, "see "+shot, PromptImages(shot))
		if _, err := os.Stat(imageMarksPath(eng.root, s)); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(promptSnapshotPath(eng.root, "s1.images")); err != nil || !bytes.Equal(b, pinned) {
		t.Fatalf("another session's marks changed the pinned prompt: %v", err)
	}
	if imageMarksPath(eng.root, "../evil") != "" || imageMarksPath(eng.root, "") != "" {
		t.Fatal("marks saved outside the folder")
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
