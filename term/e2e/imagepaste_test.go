package e2e

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitInput polls until the UI's input box holds want.
func (r *tuiRun) waitInput(want string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := r.state().Input
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("input %q, want %q\nscreen:\n%s", got, want, r.screen())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// paste sends text as a terminal's bracketed paste.
func (r *tuiRun) paste(text string) {
	r.t.Helper()
	if _, err := io.WriteString(r.keys, "\x1b[200~"+text+"\x1b[201~"); err != nil {
		r.t.Fatal(err)
	}
}

// In the real binary, on every harness: a screenshot pasted as "@/path " (as
// a multiplexer does) shows as a token in the middle of a prompt, the cursor
// moves and edits around it, and the model gets one image.
func TestPastedScreenshotReachesModelInUI(t *testing.T) {
	for _, h := range harnesses {
		t.Run(h, func(t *testing.T) {
			api := newVisionAPI(t, nil)
			r := startTUI(t, api.config(), "vision/m1", "paste"+h, "KARYA_HARNESS="+h)
			r.waitList("paste" + h)
			if h != "standard" {
				r.must("wait", "text:"+h, "--timeout", "10s") // the footer names it: the run is not standard by mistake
			}
			pic := bigPhoto(t, 1200, 800)

			r.must("type", "look at")
			r.paste("@" + pic + " ")
			r.waitInput("look at [Image #1] ")
			r.must("type", "please")
			r.must("key", "home")
			r.must("type", "now ")
			r.must("key", "end")
			r.must("key", "left")
			r.must("type", "X")
			r.waitInput("now look at [Image #1] pleasXe")
			r.must("key", "enter")
			r.must("wait", "text:saw 1 image(s).", "--timeout", "30s")
			got := api.last(t)
			if len(got.images) != 1 || !strings.Contains(got.text, "now look at \""+pic+"\" pleasXe") {
				t.Fatalf("API saw images %v, text %q", got.images, got.text)
			}
		})
	}
}

// The same forms typed or passed to karya -p, where no UI turns them into
// tokens: the server attaches the image.
func TestImagePathFormsReachAPI(t *testing.T) {
	api := newVisionAPI(t, nil)
	e := newEnv(t, api.config())
	raw, _ := os.ReadFile(bigPhoto(t, 60, 40))
	pic := filepath.Join(tempDir(t), "shot.png")
	os.WriteFile(pic, raw, 0o600)
	dir, _ := filepath.EvalSymlinks(tempDir(t))
	for _, form := range []string{"%s", "@%s", "file://%s", "\"@%s\""} {
		r := e.runIn(dir, "vision/m1", "what is "+fmt.Sprintf(form, pic)+" about")
		want(t, r, "saw 1 image(s).")
	}
}

// An ACP agent that takes images gets the pasted one; one that does not, and
// a CLI, get the path, and the user is told.
func TestAgentsGetImageOrUserIsTold(t *testing.T) {
	e := newEnv(t, config(t, fakeHTTP(t).URL+"/v1"))
	pic := bigPhoto(t, 300, 200)
	prompt := "what is \"" + pic + "\""
	notes := func(model string) (text, note string) {
		dir, _ := filepath.EvalSymlinks(tempDir(t))
		frames, _ := e.runStream(dir, model, nil, prompt)
		for _, f := range frames {
			switch f["kind"] {
			case "text":
				text += fmt.Sprint(f["text"])
			case "notice":
				note += fmt.Sprint(f["text"])
			}
		}
		if text == "" {
			t.Fatalf("%s: no answer in %v", model, frames)
		}
		return text, note
	}

	if text, note := notes("seeingacp/default"); !strings.Contains(text, "image=image/") || note != "" {
		t.Fatalf("ACP agent with images: answer %q note %q", text, note)
	}
	for _, model := range []string{"fakeacp/default", "adapter/deep", "pipe/default"} {
		text, note := notes(model)
		if strings.Contains(text, "image=image/") || !strings.Contains(note, "not sent as an image") {
			t.Fatalf("%s: answer %q note %q", model, text, note)
		}
	}
}

// The note shows in the UI, where the image was pasted.
func TestUIShowsImageNotSent(t *testing.T) {
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "pipe/default", "blindrun")
	r.paste(bigPhoto(t, 60, 40))
	r.waitInput("[Image #1] ")
	r.must("key", "enter")
	r.must("wait", "text:not sent as an image", "--timeout", "30s")
}

// "@shot.png", as the @ menu inserts it, in a UI started in a subfolder of a
// repository: the model gets the image. A thread in a worktree gets the
// worktree's copy, and a file it does not have is said.
func TestMentionedImageReachesModel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	raw, err := os.ReadFile(bigPhoto(t, 60, 40))
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(folder(t), "proj")
	sub := filepath.Join(repo, "web")
	writeFile(t, filepath.Join(sub, "shot.png"), string(raw))
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	api := newVisionAPI(t, nil)
	r := startTUIIn(t, sub, api.config(), "vision/m1", "mention", "")
	r.must("type", "what is @sho")
	r.must("wait", "text:@shot.png", "--timeout", "10s")
	r.must("key", "tab")
	r.waitInput("what is @shot.png ")
	r.must("key", "enter")
	r.must("wait", "text:saw 1 image(s).", "--timeout", "30s")
	if got := api.last(t); !strings.Contains(got.text, "@"+filepath.Join(sub, "shot.png")) {
		t.Fatalf("the model got %q", got.text)
	}
	r.must("wait", "idle", "--timeout", "30s")

	// Only the worktree has shot.png now, and only this folder has new.png.
	os.Rename(filepath.Join(sub, "shot.png"), filepath.Join(sub, "new.png"))
	so, se, code := r.e.exe(sub, 60*time.Second, nil, "", "thread", "spawn", "--session", r.state().Session, "--name", "eye", "--isolation", "worktree", "--foreground", "what is @shot.png")
	if code != 0 || !strings.Contains(so, "saw 1 image(s).") {
		t.Fatalf("worktree thread: exit %d\n%s%s", code, so, se)
	}
	if got := api.last(t); !strings.Contains(got.text, filepath.Join("proj-wt-eye", "web", "shot.png")) {
		t.Fatalf("the thread got %q", got.text)
	}
	r.must("send", "/threads") // the first open asks for the list; the next shows it
	r.must("wait", "text:Threads & Sub-agents", "--timeout", "10s")
	time.Sleep(500 * time.Millisecond)
	r.must("key", "esc")
	r.must("send", "/threads")
	r.must("wait", "text:eye", "--timeout", "10s")
	r.must("key", "enter")
	r.must("wait", "text:back to coordinator", "--timeout", "10s")
	r.must("send", "again @shot.png")
	if got := api.waitFor(t, "again @"); len(got.images) != 2 || !strings.Contains(got.text, "again @"+filepath.Join(filepath.Dir(repo), "proj-wt-eye", "web", "shot.png")) {
		t.Fatalf("typed to the thread: %d images\n%s", len(got.images), r.screen())
	}
	r.must("wait", "text:saw 2 image(s).", "--timeout", "20s")                               // the open thread shows its answer by itself
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) { // its turn must be over before the next
		if so, _, _ := r.e.exe(sub, 20*time.Second, nil, "", "thread", "list", "--session", r.state().Session, "--json"); strings.Contains(so, "saw 2 image(s).") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the thread did not finish its turn")
		}
	}
	r.must("send", "and @new.png now")
	r.must("wait", "text:was not sent as an image", "--timeout", "20s")
}

// Images named in a prompt sent by karya ctl reach the model as they do when a
// person types it: by an absolute path (C:\\... on Windows), and by "@name".
func TestCtlSendAttachesImages(t *testing.T) {
	raw, err := os.ReadFile(bigPhoto(t, 60, 40))
	if err != nil {
		t.Fatal(err)
	}
	api := newVisionAPI(t, nil)
	r := startTUI(t, api.config(), "vision/m1", "ctlimages")
	pic := filepath.Join(r.dir, "shot.png")
	writeFile(t, pic, string(raw))
	for i, prompt := range []string{"first " + pic + " please", "second @shot.png please"} {
		r.must("send", prompt)
		got := api.waitFor(t, strings.Fields(prompt)[0])
		if len(got.images) != i+1 || !strings.Contains(got.text, pic) {
			t.Fatalf("%q: %d images, text %q", prompt, len(got.images), got.text)
		}
		r.must("wait", "idle", "--timeout", "30s")
	}
}

// A long paste shows as a token; the model gets its text as it was, with no
// byte added by the terminal (Windows adds a NUL for the Shift of a capital).
func TestLongPasteReachesModel(t *testing.T) {
	api := newVisionAPI(t, nil)
	r := startTUI(t, api.config(), "vision/m1", "longpaste")
	r.paste(strings.Repeat("Some Text: \"A\"\r", 30) + "The End")
	r.must("wait", "text:[Pasted text #1", "--timeout", "10s")
	r.must("key", "enter")
	if got := api.waitFor(t, "The End"); !strings.Contains(got.text, strings.Repeat("Some Text: \"A\"\n", 30)+"The End") {
		t.Fatalf("the model got %.300q", got.text[strings.Index(got.text, "Some"):])
	}
}
