package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
)

// Every image a prompt names either goes to the model or is named in a note
// that says why not.
func TestNoteImagesSaysWhatIsNotSent(t *testing.T) {
	dir := t.TempDir()
	ok := writeImg(t, filepath.Join(dir, "ok.png"), imgBytes(t, "png", 3, 3))
	bad := writeImg(t, filepath.Join(dir, "bad.png"), []byte("not an image"))
	huge := filepath.Join(dir, "huge.png")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(maxInlineSource + 1)
	f.Close()

	api := Provider{Ref: "p/m", Style: tn.StyleOpenAI, Model: "m"}
	e := &Toolnexus{}
	e.inlineOff.Store("refused", struct{}{})
	e.acpImages.Store("sees/m", true)
	for _, c := range []struct {
		name, session string
		p             Provider
		prompt        string
		want          []string // one per note; "" = none
	}{
		{"sent", "s", api, "see " + ok, nil},
		{"no image", "s", api, "see main.go", nil},
		{"missing file", "s", api, "write " + dir + "/new.png", nil},
		{"unreadable", "s", api, "see " + ok + " " + bad, []string{"bad.png was not sent"}},
		{"too big", "s", api, "see " + huge, []string{"over the 30 MB limit"}},
		{"refused before", "refused", api, "see " + ok, []string{"refused images earlier"}},
		{"exec", "s", Provider{Ref: "cli/x", Exec: []string{"cli"}}, "see " + ok + " " + bad, []string{"The 2 images in this prompt were not sent"}},
		{"acp, text only", "s", Provider{Ref: "blind/m", ACP: []string{"a"}}, "see " + ok, []string{"takes text only"}},
		{"acp, images", "s", Provider{Ref: "sees/m", ACP: []string{"a"}}, "see " + ok, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			e.noteImages(c.session, c.p, c.prompt, PromptImages(c.prompt), func(s string) { got = append(got, s) })
			if len(got) != len(c.want) {
				t.Fatalf("notes %q, want %d", got, len(c.want))
			}
			for i, w := range c.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("note %q lacks %q", got[i], w)
				}
			}
		})
	}
	var got []string
	e.noteImages("s", api, "see "+ok+" "+bad, PromptImages(ok), func(s string) { got = append(got, s) })
	if len(got) != 1 || !strings.HasPrefix(got[0], "bad.png: not sent as an image, because you did not name it") {
		t.Fatalf("a file the user did not name: %q", got)
	}
	e.noteImages("s", api, bad, nil, nil) // nobody to tell: no crash
}

// An ACP agent that takes images gets the newest prompt's, for that call
// only: the stored history keeps the path.
func TestInlineACPSendsNewestImageOnce(t *testing.T) {
	p := writeImg(t, filepath.Join(t.TempDir(), "q.png"), imgBytes(t, "png", 3, 3))
	old := sent("old " + p)
	msgs := []any{old, map[string]any{"role": "assistant", "content": "ok"}, map[string]any{"role": "user", "content": "new " + p}}
	e := &Toolnexus{}
	pr := Provider{Ref: "a/m", ACP: []string{"agent"}}
	named(e, "s", "old "+p, "new "+p)
	if ov := e.inlineFor("s", pr, tn.BeforeLLMEvent{Messages: msgs}, nil); ov == nil || ov.Send != nil || strings.Contains(fmt.Sprint(ov.Messages), "image_url") {
		t.Fatal("an agent that never said it takes images got one")
	}
	e.acpImages.Store("a/m", true)
	ov := e.inlineFor("s", pr, tn.BeforeLLMEvent{Messages: msgs}, nil)
	if ov == nil || strings.Contains(fmt.Sprint(ov.Messages), "image_url") || len(ov.Send) != 3 {
		t.Fatalf("override %+v", ov)
	}
	if _, isText := loneText(ov.Send[0].(map[string]any)["content"]); !isText {
		t.Error("an old image was sent again")
	}
	blocks, _ := ov.Send[2].(map[string]any)["content"].([]any)
	if len(blocks) != 2 || blocks[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("newest prompt %v", ov.Send[2])
	}
}

// Images already in history are put in the shape the harness reads, both ways:
// a session can switch between freehand and the others.
func TestPartStyleRoundTrip(t *testing.T) {
	part := tn.ContentPart{Type: tn.PartImage, MimeType: "image/png", Data: "QUJD"}
	for _, from := range []tn.ClientStyle{tn.StyleOpenAI, tn.StyleAnthropic, partStyle} {
		for _, to := range []tn.ClientStyle{tn.StyleOpenAI, tn.StyleAnthropic, partStyle} {
			got, changed, drop := normalizeImageBlock(to, imageBlock(from, part))
			want, _ := json.Marshal(imageBlock(to, part))
			if b, _ := json.Marshal(got); drop || changed != (from != to) || string(b) != string(want) {
				t.Errorf("%s to %s: %s (changed %v, drop %v), want %s", from, to, b, changed, drop, want)
			}
		}
	}
}

// Picking a model turns images on again after another one refused them.
func TestSetModelTriesImagesAgain(t *testing.T) {
	eng, _ := imageEngine(t, nil)
	for _, set := range []func(string, string) (string, error){eng.SetModel, eng.SetSessionModel} {
		eng.inlineOff.Store("s1", struct{}{})
		if _, err := set("s1", "provA/alpha-model"); err != nil {
			t.Fatal(err)
		}
		if eng.noInline("s1") {
			t.Fatal("images stay off after picking a model")
		}
	}
}

// sent is a prompt of an earlier turn that may carry images, as history has it.
func sent(prompt string) map[string]any {
	return map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": prompt}}}
}

// named marks prompts as typed by the user in session, the last one now.
func named(e *Toolnexus, session string, prompts ...string) {
	for _, p := range prompts {
		e.markImages(session, p, PromptImages(p))
	}
}

// imageEngine is an engine on one fake OpenAI-style provider, provA; images
// tells how many images each request so far carried.
func imageEngine(t *testing.T, handler func(images int, w http.ResponseWriter)) (eng *Toolnexus, images func() []int) {
	t.Helper()
	open, images := imageEngines(t, handler)
	return open(), images
}

// imageEngines is imageEngine for a test that restarts: each open is a new
// engine on the same folder (root, or a new one) and history.
func imageEngines(t *testing.T, handler func(images int, w http.ResponseWriter), in ...string) (open func() *Toolnexus, images func() []int) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "fake-local-key")
	t.Setenv("KARYA_WEB", "off")
	count := func(r recordedReq) (n int) {
		for _, m := range r.Messages {
			blocks, _ := m["content"].([]any)
			for _, b := range blocks {
				if bm, _ := b.(map[string]any); bm["type"] == "image_url" {
					n++
				}
			}
		}
		return n
	}
	srv, reqs, mu := newRecordingProvider(t, func(r recordedReq, w http.ResponseWriter, _ *http.Request) {
		if handler != nil {
			handler(count(r), w)
			return
		}
		writeOpenAISSEText(w, "ok")
	})
	root := append(in, t.TempDir())[0]
	st, err := transcript.Open(filepath.Join(root, ".karya", "sessions"), transcript.Options{Sync: transcript.SyncNone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	open = func() *Toolnexus {
		eng, err := NewToolnexus(context.Background(), root, Provider{BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "alpha-model", KeyEnv: "OPENAI_API_KEY"},
			loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		reg := &providers.Registry{Model: "provA/alpha-model", P: map[string]*providers.Provider{"provA": {
			ID: "provA", Kind: providers.KindHTTP, Style: string(tn.StyleOpenAI), BaseURL: srv.URL, NoKey: true,
			Default: "alpha-model", Models: map[string]providers.Model{"alpha-model": {}}}}}
		if err := eng.UseRegistry(reg, "provA/alpha-model"); err != nil {
			t.Fatal(err)
		}
		return eng
	}
	return open, func() []int {
		mu.Lock()
		defer mu.Unlock()
		var out []int
		for _, r := range *reqs {
			out = append(out, count(r))
		}
		return out
	}
}

// A prompt sent to a child thread carries its image too, and a model that
// refuses it does not make every later turn of the thread fail.
func TestThreadPromptCarriesImage(t *testing.T) {
	p := writeImg(t, filepath.Join(t.TempDir(), "q.png"), imgBytes(t, "png", 3, 3))
	spawn := ThreadOpRequest{Op: "spawn", Mode: ModeBypass, Typed: true, Args: map[string]any{"prompt": `what is "` + p + `"`, "name": "eye", "background": false}}

	for _, h := range []string{HarnessStandard, HarnessFreehand} {
		if h == HarnessFreehand && runtime.GOOS == "windows" {
			continue
		}
		eng, images := imageEngine(t, nil)
		spawn.Args["harness"] = h
		if r := eng.ExecThreadOp(context.Background(), nil, "s1", spawn); !r.OK {
			t.Fatalf("%s: spawn: %+v", h, r)
		}
		if got := images(); len(got) != 1 || got[0] != 1 {
			t.Fatalf("%s: images per request %v, want [1]", h, got)
		}
	}
	delete(spawn.Args, "harness")

	eng, images := imageEngine(t, func(n int, w http.ResponseWriter) {
		if n > 0 {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"this model does not support image input"}}`))
			return
		}
		writeOpenAISSEText(w, "ok")
	})
	if r := eng.ExecThreadOp(context.Background(), nil, "s2", spawn); r.OK || !strings.Contains(r.Error, "stop attaching images") {
		t.Fatalf("a refusal must be said: %+v", r)
	}
	r := eng.ExecThreadOp(context.Background(), nil, "s2", ThreadOpRequest{Op: "send", Mode: ModeBypass,
		Args: map[string]any{"thread": "eye", "prompt": "go on", "background": false}})
	if !r.OK {
		t.Fatalf("the thread stays broken after a refused image: %+v (images %v)", r, images())
	}
}
