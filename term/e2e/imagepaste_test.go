//go:build !windows

package e2e

import (
	"fmt"
	"io"
	"os"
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
	for _, h := range []string{"standard", "freehand", "codemode"} {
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
	pic := filepath.Join(t.TempDir(), "shot.png")
	os.WriteFile(pic, raw, 0o600)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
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
	prompt := fmt.Sprintf("what is %q", pic)
	notes := func(model string) (text, note string) {
		dir, _ := filepath.EvalSymlinks(t.TempDir())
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
