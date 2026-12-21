package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func writePNG(t *testing.T, path string, w, h int, noisy bool) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{uint8(x), uint8(y), 90, 255}
			if noisy {
				c = color.RGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFitSize(t *testing.T) {
	for _, c := range []struct{ w, h int }{{4000, 3000}, {1568, 1568}, {3000, 200}, {800, 600}} {
		nw, nh := fitSize(c.w, c.h)
		if max(nw, nh) > maxImageSide || nw*nh > maxImagePixels+maxImageSide {
			t.Errorf("fitSize(%d,%d) = %d,%d: over the limits", c.w, c.h, nw, nh)
		}
		if c.w == 800 && (nw != 800 || nh != 600) {
			t.Errorf("a small image must not be scaled: %d,%d", nw, nh)
		}
	}
}

func TestShrinkBytesBigNoisyPhotoFitsBudget(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.png")
	writePNG(t, p, 2400, 1800, true) // incompressible: PNG would be ~13 MB
	raw, _ := os.ReadFile(p)
	r, ok := shrinkBytes(raw, "image/png")
	if !ok {
		t.Fatal("not shrunk")
	}
	if len(r.data) > maxImageBytes || r.nw*r.nh > maxImagePixels+maxImageSide || r.mime != "image/jpeg" {
		t.Fatalf("got %dx%d %s %d bytes", r.nw, r.nh, r.mime, len(r.data))
	}
}

func TestInlineImagesAddsBlocksAndKeepsBytesStable(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "shot.png")
	writePNG(t, img, 3000, 1000, false)
	msgs := []any{
		map[string]any{"role": "user", "content": "what is in " + img + " ?"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "a gradient"}}},
		map[string]any{"role": "user", "content": "and /no/such/file.png"},
	}
	e := &Toolnexus{}
	named(e, "s", "what is in "+img+" ?")
	ov, n := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil)
	if n != 1 || ov == nil {
		t.Fatalf("inlined %d", n)
	}
	first, _ := json.Marshal(ov.Messages)
	blocks := ov.Messages[0].(map[string]any)["content"].([]any)
	data, _ := base64.StdEncoding.DecodeString(blocks[1].(map[string]any)["data"].(string))
	cfg, ok := decodable(data)
	if !ok || cfg.Width > maxImageSide {
		t.Fatalf("sent image %v %v", cfg, ok)
	}
	if _, isStr := msgs[0].(map[string]any)["content"].(string); !isStr {
		t.Fatal("the stored history was changed")
	}
	ov2, _ := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil)
	second, _ := json.Marshal(ov2.Messages)
	if !bytes.Equal(first, second) {
		t.Fatal("two requests differ: the prompt cache would miss")
	}

	ovo, _ := e.inlineImages("s", false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: msgs}, nil)
	if b, _ := json.Marshal(ovo.Messages); !strings.Contains(string(b), `"url":"data:image/png;base64,`) {
		t.Fatalf("openai block missing: %.200s", b)
	}

	e.inlineOff.Store("s", struct{}{})
	if _, n := e.inlineImages("s", e.noInline("s"), tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil); n != 0 {
		t.Fatal("inlining must stay off after a refusal")
	}
}

func TestInlineSkipsFakeImage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fake.png")
	os.WriteFile(p, []byte("not a png"), 0o600)
	e := &Toolnexus{}
	named(e, "s", p)
	msgs := []any{map[string]any{"role": "user", "content": p}}
	if _, n := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil); n != 0 {
		t.Fatal("a corrupt image was inlined")
	}
}

func TestRejectAfterInlineTurnsInliningOff(t *testing.T) {
	e := &Toolnexus{store: tn.NewInMemoryConversationStore()}
	e.inlineNow.Store("s", 2)
	err := e.repairAfterReject("s", Provider{}, nil, &tn.ProviderError{Status: 400, Body: "model does not support images"})
	if !e.noInline("s") || !strings.Contains(err.Error(), "stop attaching images") {
		t.Fatalf("err=%v off=%v", err, e.noInline("s"))
	}
}

func TestPromptImagePathsQuotedWithSpaces(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "my shot.png"), filepath.Join(dir, "plain.jpg")
	os.WriteFile(a, []byte("x"), 0o600)
	os.WriteFile(b, []byte("x"), 0o600)
	got := promptImagePaths("see \"" + a + "\" and " + b + " and /nope/x.png")
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("got %q", got)
	}
}

func TestInlineImagesNormalizesAcrossProviderSwitch(t *testing.T) {
	e := &Toolnexus{}

	// 1. Anthropic image block in history -> switching to OpenAI/Google converts to image_url.
	anthMsgs := []any{
		map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "see /tmp/shot.png"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "QUJD"}},
			},
		},
	}
	ov, _ := e.inlineImages("s", false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: anthMsgs}, nil)
	if ov == nil {
		t.Fatal("expected override converting anthropic image block to openai")
	}
	b, _ := json.Marshal(ov.Messages)
	if !strings.Contains(string(b), `"type":"image_url"`) || !strings.Contains(string(b), `"url":"data:image/png;base64,QUJD"`) {
		t.Fatalf("expected openai image_url block, got %s", b)
	}

	// 2. OpenAI image_url block in history -> switching to Anthropic converts to
	// a toolnexus part, which toolnexus sends as image/source; next to a tool
	// result, which goes out as it is, to image/source.
	ov2, _ := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: ov.Messages}, nil)
	if ov2 == nil {
		t.Fatal("expected override converting openai image_url block to anthropic")
	}
	b2, _ := json.Marshal(ov2.Messages)
	if !strings.Contains(string(b2), `"type":"image"`) || !strings.Contains(string(b2), `"mimeType":"image/png"`) || !strings.Contains(string(b2), `"data":"QUJD"`) {
		t.Fatalf("expected an image part, got %s", b2)
	}
	mixed := []any{map[string]any{"role": "user", "content": append([]any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": "x"}},
		ov.Messages[0].(map[string]any)["content"].([]any)...)}}
	ovm, _ := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: mixed}, nil)
	if bm, _ := json.Marshal(ovm); !strings.Contains(string(bm), `"media_type":"image/png"`) {
		t.Fatalf("expected anthropic image block, got %s", bm)
	}

	// 3. Malformed image block (neither data nor url) is dropped, keeping the text path.
	badMsgs := []any{
		map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "see /tmp/shot.png"},
				map[string]any{"type": "image"},
			},
		},
	}
	ov3, _ := e.inlineImages("s", false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: badMsgs}, nil)
	if ov3 == nil {
		t.Fatal("expected override dropping malformed image block")
	}
	blocks := ov3.Messages[0].(map[string]any)["content"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["text"] != "see /tmp/shot.png" {
		t.Fatalf("expected only text block with path, got %#v", blocks)
	}
}
