package server

import (
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A prompt's image reaches the model in the form its API takes, on either
// harness, in that turn and the next, also from a history that an older
// version saved in Anthropic's form.
func TestImageReachesEveryAPI(t *testing.T) {
	for _, style := range bothStyles {
		for _, harness := range []string{HarnessStandard, HarnessFreehand} {
			t.Run(string(style)+"/"+harness, func(t *testing.T) {
				isolate(t)
				t.Setenv("KARYA_HARNESS", harness)
				shot := writeImg(t, filepath.Join(t.TempDir(), "shot.png"), imgBytes(t, "png", 30, 20))
				f := newScriptedLLM(t, style, func(llmCall, int) llmReply { return llmReply{text: "ok", in: 100, out: 5} })
				e, _, st := newEngine(t, f.provider())
				streamTurn(t, e, "s1", "see "+shot, PromptImages(shot))
				streamTurn(t, e, "s1", "go on", nil)
				old := []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "see " + shot},
					imageBlock(tn.StyleAnthropic, encodeImageFile(shot))}}, map[string]any{"role": "assistant", "content": "ok"}}
				if err := st.Save("s2", old); err != nil {
					t.Fatal(err)
				}
				streamTurn(t, e, "s2", "go on", nil)
				want := `"image_url":{"url":"data:image/png;base64,`
				if style == tn.StyleAnthropic {
					want = `"media_type":"image/png"`
				}
				calls := f.got()
				if len(calls) != 3 {
					t.Fatalf("%d requests, want 3", len(calls))
				}
				for i, c := range calls {
					if n := imagesFor(c, shot); n != 1 || !strings.Contains(c.messages(), want) {
						t.Errorf("request %d has %d images: %.300s", i+1, n, c.messages())
					}
				}
			})
		}
	}
}

// imagesFor counts the images of the user message that says text.
func imagesFor(c llmCall, text string) (n int) {
	msgs, _ := c.body["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] != "user" || !strings.Contains(promptText(mm), text) {
			continue
		}
		blocks, _ := mm["content"].([]any)
		for _, b := range blocks {
			if bm, _ := b.(map[string]any); bm["type"] == "image" || bm["type"] == "image_url" {
				n++
			}
		}
	}
	return n
}
