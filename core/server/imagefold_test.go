package server

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// realSize is a request's size as a provider counts it: an image is about a
// thousand tokens, however long its base64 is.
func realSize(c llmCall) int {
	msgs, _ := c.body["messages"].([]any)
	light, n := replaceBinary(msgs, imageTypes, "")
	return (len(js(light))+len(js(c.body["tools"]))+len(c.system))/4 + 1000*n
}

// A compaction inside a long turn keeps the image of the prompt the turn is
// for. An earlier prompt's image goes with that prompt, and the user is told.
func TestCompactionInALongTurnKeepsItsImage(t *testing.T) {
	for _, style := range bothStyles {
		for _, harness := range []string{HarnessStandard, HarnessFreehand} {
			t.Run(string(style)+"/"+harness, func(t *testing.T) {
				isolate(t)
				t.Setenv("KARYA_HARNESS", harness)
				dir := t.TempDir()
				old, cur := filepath.Join(dir, "old.png"), filepath.Join(dir, "cur.png")
				writePNG(t, old, 200, 150, true) // about 30,000 tokens, if its base64 were text
				writePNG(t, cur, 190, 150, true)
				var turns, sums []llmCall
				f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
					size := realSize(c)
					if isSummaryCall(c) {
						sums = append(sums, c)
						return llmReply{text: strings.Repeat("a summary of the work. ", 40), in: size, out: 250}
					}
					turns = append(turns, c)
					if !strings.Contains(c.messages(), "THE LONG TASK") || len(turns) > 30 {
						return llmReply{text: "done", in: size, out: 5}
					}
					return llmReply{tool: "bash", args: map[string]any{"command": fmt.Sprintf("printf 'result-%d '; printf 'x%%.0s' $(seq 1 4000)", len(turns))}, in: size, out: 60}
				})
				p := f.provider()
				p.ContextWindow, p.CompactFraction = 40_000, 0.5
				e, _, _ := newEngine(t, p)
				streamTurn(t, e, "s1", "look at "+old, PromptImages(old))
				if n := imagesFor(turns[0], old); n != 1 {
					t.Fatalf("the first request has %d images", n)
				}
				notes := streamTurn(t, e, "s1", "THE LONG TASK "+cur, PromptImages(cur))
				if len(sums) == 0 {
					t.Fatal("no compaction; the test proves nothing")
				}
				for i, c := range turns[1:] {
					if n := imagesFor(c, "THE LONG TASK"); n != 1 {
						t.Fatalf("request %d carries the turn's own image %d times", i+2, n)
					}
				}
				for _, c := range sums {
					if s := c.messages(); strings.Contains(s, encodeImageFile(old).Data[:200]) || strings.Contains(s, encodeImageFile(cur).Data[:200]) {
						t.Errorf("a summary call has image data as text (%d bytes)", len(js(c.body)))
					}
				}
				last := turns[len(turns)-1]
				if n := imagesFor(last, old); n != 0 || strings.Count(strings.Join(notes, "\n"), "image") != 1 {
					t.Errorf("the earlier image: %d left, notes %q", n, notes)
				}
				if len(sums) > 4 {
					t.Errorf("%d summary calls", len(sums))
				}
			})
		}
	}
}

// A screenshot in the history is not a full context: after a restart, when
// only an estimate is there, nothing is compacted.
func TestAnImageDoesNotCauseACompaction(t *testing.T) {
	isolate(t)
	shot := filepath.Join(t.TempDir(), "shot.png")
	writePNG(t, shot, 1500, 1000, true)
	f := newScriptedLLM(t, tn.StyleAnthropic, func(c llmCall, _ int) llmReply {
		return llmReply{text: "ok", in: realSize(c), out: 5}
	})
	e, _, st := newEngine(t, f.provider())
	streamTurn(t, e, "s1", "see "+shot, PromptImages(shot))
	hist, _ := st.Get("s1")
	b, _ := json.Marshal(hist)
	t.Logf("history is %d bytes", len(b))
	e.anchors.set("s1", anchor{}) // as after a restart
	streamTurn(t, e, "s1", "go on", nil)
	calls := f.got()
	for _, c := range calls {
		if isSummaryCall(c) {
			t.Fatal("compacted because of an image")
		}
	}
	if n := imagesFor(calls[len(calls)-1], shot); n != 1 {
		t.Fatalf("the image is in the next request %d times", n)
	}
}
