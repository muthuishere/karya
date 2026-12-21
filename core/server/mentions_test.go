package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

func TestAttachMentions(t *testing.T) {
	dir := t.TempDir()
	png := imgBytes(t, "png", 3, 3)
	os.MkdirAll(filepath.Join(dir, "a dir"), 0o755)
	os.Mkdir(filepath.Join(dir, "folder.png"), 0o755)
	shot := writeImg(t, filepath.Join(dir, "shot.png"), png)
	up := writeImg(t, filepath.Join(dir, "UP.JPG"), png)
	spaced := writeImg(t, filepath.Join(dir, "a dir", "my shot.png"), png)
	apos := writeImg(t, filepath.Join(dir, "it's.png"), png)

	for _, c := range []struct{ in, want, note string }{
		{"@shot.png ", "@" + shot + " ", ""},
		{"see @./shot.png, ok", "see @" + shot + ", ok", ""},
		{"(@shot.png)", "(@" + shot + ")", ""},
		{"end @shot.png.", "end @" + shot + ".", ""},
		{"@shot.png and @UP.JPG\n@shot.png", "@" + shot + " and @" + up + "\n@" + shot, ""},
		{"@a dir/my shot.png please", "@\"" + spaced + "\" please", ""}, // as the @ menu inserts it
		{"\"@a dir/my shot.png\" x", "@\"" + spaced + "\" x", ""},
		{"@'shot.png' x", "@" + shot + " x", ""},
		{"@it's.png", "@\"" + apos + "\"", ""},
		{"@gone.png and @gone.png", "@gone.png and @gone.png", "no such file"},
		{"@folder.png", "@folder.png", "no such file"},
		// not a mention of an image
		{"shot.png me@shot.png", "shot.png me@shot.png", ""},
		{"@shot.png.bak @shot.pngs @main.go @", "@shot.png.bak @shot.pngs @main.go @", ""},
		{"@bob look at x.png", "@bob look at x.png", ""},
		// found without this
		{"@" + shot + " @~/x.png @file:///x.png", "@" + shot + " @~/x.png @file:///x.png", ""},
	} {
		got, notes := AttachMentions([]string{dir}, c.in)
		if got != c.want || (c.note == "") != (len(notes) == 0) || !strings.Contains(strings.Join(notes, ""), c.note) || len(notes) > 1 {
			t.Errorf("%q\n got %q %q\nwant %q %q", c.in, got, notes, c.want, c.note)
		}
		for _, w := range []string{shot, up, spaced, apos} { // what it names, the server attaches
			if strings.Contains(c.want, w) && !strings.Contains(strings.Join(promptImagePaths(got), "\n"), w) {
				t.Errorf("%q: %s is not attached", got, w)
			}
		}
	}
	if got, notes := AttachMentions([]string{""}, "@shot.png"); got != "@shot.png" || notes != nil {
		t.Errorf("no folder: %q %q", got, notes)
	}
}

// Only what a person typed is resolved: a message from another agent, or a
// prompt the server injects, keeps its "@shot.png" as text. The frames carry
// the line as typed, also when a queued prompt starts.
func TestOnlyTypedMentionsAttach(t *testing.T) {
	h := startCmd(t, reply{texts: []string{"ok"}}, reply{texts: []string{"ok"}}, map[string]string{"look": "Look at $ARGUMENTS and @logo.png"})
	h.srv.Root = h.root
	shot := writeImg(t, filepath.Join(h.root, "shot.png"), imgBytes(t, "png", 3, 3))
	c := h.dial(t)
	run := func(f wire.Frame) (session, stored string, notices, lines []string) {
		f.Kind, f.Mode = wire.KindSubmit, ModeBypass
		c.send(f)
		for _, g := range c.until(wire.KindDone) {
			session = g.Session
			switch g.Kind {
			case wire.KindNotice:
				notices = append(notices, g.Text)
			case wire.KindQueued:
				lines = append(lines, g.Text)
			}
		}
		return session, userText(t, h, session), notices, lines
	}

	sess, got, notes, lines := run(wire.Frame{Prompt: "see @shot.png", Typed: true})
	if !strings.Contains(got, "@"+shot) || !strings.Contains(got, "image_url") || len(notes) != 0 || len(lines) != 1 || lines[0] != "see @shot.png" {
		t.Fatalf("typed: stored %.200q notices %q lines %q", got, notes, lines)
	}
	if _, got, notes, _ = run(wire.Frame{Prompt: "see @gone.png", Typed: true, Session: sess}); got != "see @gone.png" || len(notes) != 1 || !strings.Contains(notes[0], "@gone.png was not sent as an image") {
		t.Fatalf("missing: stored %q notices %q", got, notes)
	}
	// A command's own text is not typed; its arguments are.
	if _, got, notes, _ = run(wire.Frame{Prompt: "/look @shot.png", Typed: true, Session: sess}); !strings.Contains(got, "@"+shot+" and @logo.png") || len(notes) != 0 {
		t.Fatalf("command: stored %.200q notices %q", got, notes)
	}
	// Queued behind a running turn: the same, once it starts.
	for _, p := range []string{"first", "queued @shot.png"} {
		c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: p, Typed: true, Session: sess, Mode: ModeBypass})
	}
	for _, f := range append(c.until(wire.KindDone), c.until(wire.KindDone)...) {
		if f.Kind == wire.KindQueued && f.Text != "first" && f.Text != "queued @shot.png" {
			t.Fatalf("queued frame %q is not the line as typed", f.Text)
		}
	}
	if got := userText(t, h, sess); !strings.Contains(got, "queued @"+shot) || !strings.Contains(got, "image_url") {
		t.Fatalf("queued: stored %.200q", got)
	}
	if _, got, notes, _ = run(wire.Frame{Prompt: "see @shot.png @gone.png", Session: sess}); got != "see @shot.png @gone.png" || len(notes) != 0 {
		t.Fatalf("another agent's: stored %q notices %q", got, notes)
	}
	no, err := h.srv.Inject(sess, "see @shot.png", ModeBypass)
	if err != nil {
		t.Fatal(err)
	}
	for f := c.recv(); f.Kind != wire.KindDone || f.Turn != no; f = c.recv() {
	}
	if got := userText(t, h, sess); got != "see @shot.png" {
		t.Fatalf("injected: stored %q", got)
	}
}

// A thread looks in its own folder. In a worktree that is the worktree, with
// the session's subfolder first; a model's own thread prompt is left alone.
func TestThreadMentionsUseThreadFolder(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	repo := filepath.Join(t.TempDir(), "proj")
	sub := filepath.Join(repo, "web")
	os.MkdirAll(sub, 0o755)
	writeImg(t, filepath.Join(sub, "shot.png"), imgBytes(t, "png", 3, 3))
	writeImg(t, filepath.Join(repo, "top.png"), imgBytes(t, "png", 3, 3))
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	open, images := imageEngines(t, nil, sub)
	eng := open()
	os.Remove(filepath.Join(sub, "shot.png"))                            // only the worktree has it now
	writeImg(t, filepath.Join(sub, "new.png"), imgBytes(t, "png", 3, 3)) // only the session's folder has it

	op := func(o string, typed bool, args map[string]any) ThreadOpResponse {
		t.Helper()
		args["background"] = false
		r := eng.ExecThreadOp(context.Background(), nil, "s1", ThreadOpRequest{Op: o, Mode: ModeBypass, Typed: typed, Args: args})
		if !r.OK {
			t.Fatalf("%s: %+v", o, r)
		}
		return r
	}
	newest := func() int { n := images(); return n[len(n)-1] }
	op("spawn", true, map[string]any{"name": "wt", "isolation": ThreadIsolationWorktree, "prompt": "what is @shot.png and @top.png"})
	if newest() != 2 {
		t.Fatalf("worktree thread: images %v, want 2 in the last request", images())
	}
	te, err := eng.findThread("s1", "wt")
	if err != nil {
		t.Fatal(err)
	}
	dirs := te.meta.mentionDirs(sub)
	if len(dirs) != 2 || dirs[0] != filepath.Join(te.meta.Worktree, "web") || dirs[1] != te.meta.Worktree {
		t.Fatalf("folders %q", dirs)
	}
	if out, notes := AttachMentions(dirs, "@new.png"); out != "@new.png" || len(notes) != 1 {
		t.Fatalf("a file only the session's folder has: %q %q", out, notes)
	}
	op("spawn", true, map[string]any{"name": "shared", "prompt": "what is @new.png"})
	if newest() != 1 {
		t.Fatalf("shared thread: images %v, want 1 in the last request", images())
	}
	op("spawn", false, map[string]any{"name": "model", "prompt": "what is @new.png"})
	if newest() != 0 {
		t.Fatalf("a prompt nobody typed: images %v, want 0 in the last request", images())
	}
}
