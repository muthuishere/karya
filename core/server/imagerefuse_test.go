package server

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A model that refuses an image, in the main session and in a thread: the user
// is told that images are off, the next prompt works and says why its image is
// not sent, and the log has one line per refusal, without the prompt.
func TestImageRefusalIsToldAndLogged(t *testing.T) {
	shot := writeImg(t, filepath.Join(t.TempDir(), "my-secret-plan.png"), imgBytes(t, "png", 3, 3))
	eng, images := imageEngine(t, func(n int, w http.ResponseWriter) {
		if n > 0 {
			http.Error(w, `{"error":{"message":"Invalid value: 'see hunter2'. this model does not support image input","type":"invalid_request_error","param":"messages[1].content[1].type"}}`, http.StatusBadRequest)
			return
		}
		writeOpenAISSEText(w, "ok")
	})
	lines := logLines(t)
	text := "see hunter2 " + shot
	thread := func(op string) ThreadOpResponse {
		return eng.ExecThreadOp(context.Background(), nil, "s1", ThreadOpRequest{Op: op, Mode: ModeBypass, Typed: true,
			Args: map[string]any{"name": "a", "thread": "a", "prompt": text, "background": false}})
	}

	ch, err := eng.Stream(t.Context(), "s1", text, TurnHooks{Mode: ModeBypass, Images: PromptImages(shot)})
	if err != nil {
		t.Fatal(err)
	}
	said := ""
	for ev := range ch {
		if ev.Type == "error" {
			said += ev.Err.Error()
		}
	}
	if !strings.Contains(said, "Karya will stop attaching images in this session") {
		t.Fatalf("the user is told %q", said)
	}
	if notes := streamTurn(t, eng, "s1", text, PromptImages(shot)); newestCount(images()) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "refused images earlier in this session") {
		t.Fatalf("the next prompt: images %v notes %q", images(), notes)
	}
	if r := thread("spawn"); !strings.Contains(js(r), "Karya will stop attaching images in this session") {
		t.Fatalf("the thread's user is told %s", js(r))
	}

	var got []string
	for _, l := range lines() {
		if strings.Contains(l, "hunter2") || strings.Contains(l, "secret-plan") {
			t.Errorf("a line has the prompt: %s", l)
		}
		if strings.Contains(l, "rejected the request") {
			got = append(got, l)
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d lines about 2 refusals: %q", len(got), got)
	}
	for i, id := range []string{"session s1: ", "session s1::thread::"} {
		for _, w := range []string{id, "alpha-model rejected the request (400 invalid_request_error, at messages[1].content[1].type", "does not support image input", "not attaching images from now on"} {
			if !strings.Contains(got[i], w) {
				t.Errorf("line %d lacks %q: %s", i+1, w, got[i])
			}
		}
	}
	eng.refused.Range(func(k, _ any) bool { t.Errorf("the refused request of %v is still held", k); return true })
}

// /compact says how many images went into the summary; the newest prompt
// keeps its own.
func TestCompactNowTellsAboutImages(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	old, cur := writeImg(t, filepath.Join(dir, "old.png"), imgBytes(t, "png", 30, 20)), writeImg(t, filepath.Join(dir, "cur.png"), imgBytes(t, "png", 20, 30))
	f := newScriptedLLM(t, tn.StyleAnthropic, func(c llmCall, _ int) llmReply {
		if isSummaryCall(c) {
			return llmReply{text: "short", in: 100, out: 5}
		}
		return llmReply{text: strings.Repeat("a long answer line. ", 100), in: 100, out: 5}
	})
	e, _, _ := newEngine(t, f.provider())
	streamTurn(t, e, "s1", "look at "+old, PromptImages(old))
	streamTurn(t, e, "s1", "and at "+cur, PromptImages(cur))
	res, err := e.Compact(t.Context(), "s1", "")
	if err != nil || res.Images != 1 {
		t.Fatalf("%+v %v, want 1 image", res, err)
	}
	streamTurn(t, e, "s1", "go on", nil)
	calls := f.got()
	if last := calls[len(calls)-1]; imagesFor(last, cur) != 1 || imagesFor(last, old) != 0 {
		t.Fatalf("after /compact: %d of the newest prompt's image, %d of the old one's", imagesFor(last, cur), imagesFor(last, old))
	}
}
