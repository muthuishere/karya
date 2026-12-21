package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// tinyWebP is a 4x3 lossless WebP made with `cwebp -lossless` (a fixture,
// not hand-typed bytes).
const tinyWebP = "UklGRhwAAABXRUJQVlA4TA8AAAAvA4AAAAcQ/Y/+ByKi/wEA"

func imgBytes(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), 120, 255})
		}
	}
	var b bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	case "webp":
		raw, _ := base64.StdEncoding.DecodeString(tinyWebP)
		return raw
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func writeImg(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEncodeImageFileFormats(t *testing.T) {
	dir := t.TempDir()
	pngData := imgBytes(t, "png", 40, 30)
	cases := []struct {
		name, file string
		data       []byte
		wantMime   string // "" = not sent
	}{
		{"png", "a.png", pngData, "image/png"},
		{"jpeg", "b.jpg", imgBytes(t, "jpeg", 40, 30), "image/jpeg"},
		{"upper ext", "c.JPEG", imgBytes(t, "jpeg", 40, 30), "image/jpeg"},
		{"gif becomes png", "d.gif", imgBytes(t, "gif", 40, 30), "image/png"},
		{"webp becomes png", "e.webp", imgBytes(t, "webp", 0, 0), "image/png"},
		// The bytes decide, not the name: a provider refuses a JPEG labelled
		// image/png, and that refusal turns inlining off for the session.
		{"jpeg named png", "f.png", imgBytes(t, "jpeg", 40, 30), "image/jpeg"},
		{"gif named png", "g.png", imgBytes(t, "gif", 40, 30), "image/png"},
		{"png named jpg", "h.jpg", pngData, "image/png"},
		{"text named png", "i.png", []byte("not an image at all"), ""},
		{"empty file", "j.png", nil, ""},
		{"truncated png", "k.png", pngData[:len(pngData)/2], ""},
		{"header only", "l.png", pngData[:33], ""},
	}
	for _, c := range cases {
		p := writeImg(t, filepath.Join(dir, c.file), c.data)
		part := encodeImageFile(p)
		if part.MimeType != c.wantMime || (c.wantMime == "") != (part.Data == "") {
			t.Errorf("%s: mime %q data=%d, want %q", c.name, part.MimeType, len(part.Data), c.wantMime)
			continue
		}
		if c.wantMime == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(part.Data)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || "image/"+format != part.MimeType {
			t.Errorf("%s: sent %s labelled %s (%v)", c.name, format, part.MimeType, err)
		}
	}
	if part := encodeImageFile(filepath.Join(dir, "missing.png")); part.Data != "" {
		t.Error("a missing file was encoded")
	}
}

func TestShrinkBytesSmallAndBad(t *testing.T) {
	if _, ok := shrinkBytes(imgBytes(t, "png", 10, 10), "image/png"); ok {
		t.Error("a small PNG should be sent as is")
	}
	if _, ok := shrinkBytes(imgBytes(t, "jpeg", 10, 10), "image/jpeg"); ok {
		t.Error("a small JPEG should be sent as is")
	}
	if r, ok := shrinkBytes(imgBytes(t, "gif", 10, 10), "image/gif"); !ok || r.mime != "image/png" {
		t.Errorf("GIF should be converted: %v %q", ok, r.mime)
	}
	if _, ok := shrinkBytes([]byte("junk"), "image/png"); ok {
		t.Error("junk shrunk")
	}
	if _, ok := shrinkBytes(nil, ""); ok {
		t.Error("nil shrunk")
	}
	// Very wide strip: both edges stay >= 1 px.
	r, ok := shrinkBytes(imgBytes(t, "png", 4000, 2), "image/png")
	if !ok || r.nw > maxImageSide || r.nh < 1 {
		t.Fatalf("strip: %v %dx%d", ok, r.nw, r.nh)
	}
	if n := r.note(8000); !strings.Contains(n, "4000x2") || !strings.Contains(n, fmt.Sprintf("%dx%d", r.nw, r.nh)) {
		t.Errorf("note %q", n)
	}
}

func TestFitSizeEdges(t *testing.T) {
	for _, c := range []struct{ w, h int }{{0, 0}, {1, 1}, {1, 100000}, {100000, 1}, {1568, 1}, {1569, 1569}, {1072, 1072}} {
		nw, nh := fitSize(c.w, c.h)
		if c.w > 0 && (nw < 1 || nh < 1) {
			t.Errorf("fitSize(%d,%d) = %d,%d: zero edge", c.w, c.h, nw, nh)
		}
		if nw > c.w || nh > c.h {
			t.Errorf("fitSize(%d,%d) = %d,%d: scaled up", c.w, c.h, nw, nh)
		}
		if max(nw, nh) > maxImageSide || float64(nw)*float64(nh) > maxImagePixels+1 {
			t.Errorf("fitSize(%d,%d) = %d,%d: over the limits", c.w, c.h, nw, nh)
		}
	}
}

func TestShrinkImagePart(t *testing.T) {
	bad := tn.ContentPart{Type: tn.PartImage, MimeType: "image/png", Data: "!!!not base64"}
	if q, _, ok := shrinkImage(bad); ok || q.Data != bad.Data {
		t.Error("bad base64 must pass through unchanged")
	}
	big := tn.ContentPart{Type: tn.PartImage, MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(imgBytes(t, "png", 2000, 1500))}
	q, note, ok := shrinkImage(big)
	if !ok || !strings.HasPrefix(note, "[resized 2000x1500") || q.Type != tn.PartImage {
		t.Fatalf("big: %v %q", ok, note)
	}
}

func TestShrinkingReadOnlyTouchesImages(t *testing.T) {
	big := base64.StdEncoding.EncodeToString(imgBytes(t, "png", 2000, 1500))
	tool := shrinkingRead(tn.Tool{Name: "read", Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
		return tn.ToolResult{Output: "f.png", Parts: []tn.ContentPart{
			{Type: tn.PartImage, MimeType: "image/png", Data: big},
			{Type: tn.PartImage, MimeType: "image/png"},
			{Type: "text", Data: "hello"},
		}}, nil
	}})
	res, err := tool.Execute(nil, nil)
	if err != nil || res.Parts[0].Data == big || res.Parts[1].Data != "" || res.Parts[2].Data != "hello" || !strings.Contains(res.Output, "[resized") {
		t.Fatalf("got %+v %v", res.Output, err)
	}
	errTool := shrinkingRead(tn.Tool{Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
		return tn.ToolResult{}, fmt.Errorf("boom")
	}})
	if _, err := errTool.Execute(nil, nil); err == nil {
		t.Fatal("error swallowed")
	}
}

func TestPromptImagePathsForms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o600)
		return p
	}
	a, b, c := mk("a.png"), mk("b.JPG"), mk("dir with space/c d.webp")
	jpeg := mk("e.jpeg")
	apos := writeImg(t, filepath.Join(dir, "Bob's shot.png"), imgBytes(t, "png", 3, 3))
	homeImg := filepath.Join(home, "shot.gif")
	os.WriteFile(homeImg, []byte("x"), 0o600)
	os.Mkdir(filepath.Join(dir, "folder.png"), 0o755)
	cases := []struct {
		text string
		want []string
	}{
		{a, []string{a}},
		{"see " + a + ".", []string{a}},
		{"(" + a + ")", []string{a}},
		{"[" + b + "]", []string{b}},
		{"look: " + a + ", " + b + "!", []string{a, b}},
		{"'" + c + "' and \"" + a + "\"", []string{c, a}},
		{"twice " + a + " " + a, []string{a}},
		{"~/shot.gif please", []string{homeImg}},
		{"\"~/shot.gif\"", []string{homeImg}},
		{a + "x is not it", nil},
		{"https://example.com" + a, nil},
		{"file://" + a, []string{a}}, // as some terminals paste a saved screenshot
		{"file://localhost" + a, []string{a}},
		{"file://" + strings.ReplaceAll(c, " ", "%20"), []string{c}},
		{"@" + a, []string{a}},
		{"look at @" + a + " please", []string{a}},
		{"\"@" + c + "\"", []string{c}},
		{"\"" + apos + "\"", []string{apos}},
		{"what is\"" + c + "\"this", []string{c}}, // a pasted token against a word
		{"mail@" + a, nil},
		{"no/leading/slash.png", nil},
		{filepath.Join(dir, "folder.png"), nil},
		{filepath.Join(dir, "missing.png"), nil},
		{"line one\n" + jpeg + "\nline three", []string{jpeg}},
	}
	for _, cs := range cases {
		got := promptImagePaths(cs.text)
		if strings.Join(got, "|") != strings.Join(cs.want, "|") {
			t.Errorf("promptImagePaths(%q) = %q, want %q", cs.text, got, cs.want)
		}
	}
}

func TestPromptImageRegexWindowsPaths(t *testing.T) {
	// The files cannot exist here; check that the patterns pick the paths.
	for text, want := range map[string]string{
		`see C:\Users\me\shot.png now`:      `C:\Users\me\shot.png`,
		`"D:\My Pictures\a b.jpeg"`:         `D:\My Pictures\a b.jpeg`,
		`(c:\x\y.GIF)`:                      `c:\x\y.GIF`,
		`'E:\folder name\screen shot.webp'`: `E:\folder name\screen shot.webp`,
	} {
		var got string
		if m := quotedImageRe.FindStringSubmatch(text); m != nil {
			got = m[1]
		} else if m := promptImageRe.FindStringSubmatch(text); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestPromptImagePathsSkipsHugeFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "huge.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(maxInlineSource + 1) // sparse: no real disk use
	f.Close()
	if got := promptImagePaths(p); len(got) != 0 {
		t.Fatalf("a file over %d bytes was picked: %v", maxInlineSource, got)
	}
}

func TestImageCacheInvalidation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.png")
	writeImg(t, p, imgBytes(t, "png", 20, 20))
	var c imageCache
	first, ok := c.get(p)
	if !ok {
		t.Fatal("not encoded")
	}
	again, _ := c.get(p)
	if again.Data != first.Data {
		t.Fatal("cache returned different bytes")
	}
	// Different size: re-encoded.
	writeImg(t, p, imgBytes(t, "png", 30, 30))
	changed, ok := c.get(p)
	if !ok || changed.Data == first.Data {
		t.Fatal("a resized file was served from the cache")
	}
	// Same size, new mtime: re-encoded (here: now a JPEG of the same length
	// is unlikely, so swap to junk of the same size and expect a miss).
	st, _ := os.Stat(p)
	junk := bytes.Repeat([]byte("j"), int(st.Size()))
	writeImg(t, p, junk)
	future := time.Now().Add(time.Hour)
	os.Chtimes(p, future, future)
	if _, ok := c.get(p); ok {
		t.Fatal("same size, new mtime: the stale image was served")
	}
	os.Remove(p)
	if _, ok := c.get(p); ok {
		t.Fatal("a deleted file was served")
	}
}

func TestImageCacheResetsPastLimit(t *testing.T) {
	dir := t.TempDir()
	p := writeImg(t, filepath.Join(dir, "x.png"), imgBytes(t, "png", 4, 4))
	var c imageCache
	c.m = map[string]inlined{}
	for i := 0; i < 300; i++ {
		c.m[fmt.Sprint(i)] = inlined{}
	}
	c.get(p)
	if len(c.m) != 1 {
		t.Fatalf("cache not reset past its cap: %d entries", len(c.m))
	}
}

func TestInlineImagesBudgetAcrossPrompts(t *testing.T) {
	dir := t.TempDir()
	var msgs []any
	e := &Toolnexus{}
	n := maxInlineImages + 5
	for i := 0; i < n; i++ {
		p := writeImg(t, filepath.Join(dir, fmt.Sprintf("i%02d.png", i)), imgBytes(t, "png", 3, 3))
		msgs = append(msgs, sent("img "+p))
		named(e, "s", "img "+p)
		msgs = append(msgs, map[string]any{"role": "assistant", "content": "ok"})
	}
	ov, added := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil)
	if added != maxInlineImages {
		t.Fatalf("added %d, want %d", added, maxInlineImages)
	}
	// The newest prompts carry images; the oldest keep only their path.
	if _, isText := loneText(ov.Messages[0].(map[string]any)["content"]); !isText {
		t.Error("the oldest prompt got an image past the budget")
	}
	if _, isText := loneText(ov.Messages[2*(n-1)].(map[string]any)["content"]); isText {
		t.Error("the newest prompt has no image")
	}
	for i, m := range msgs {
		if _, isStr := m.(map[string]any)["content"].(string); !isStr && len(m.(map[string]any)["content"].([]any)) != 1 {
			t.Fatalf("stored message %d changed", i)
		}
	}
}

func TestInlineImagesSkipsNonUserAndKeepsOverride(t *testing.T) {
	p := writeImg(t, filepath.Join(t.TempDir(), "o.png"), imgBytes(t, "png", 3, 3))
	e := &Toolnexus{}
	named(e, "s", "I saw "+p, p)
	msgs := []any{
		map[string]any{"role": "assistant", "content": "I saw " + p},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": p}, map[string]any{"type": "text", "text": "x"}}}, // already blocks
		"not a map",
		map[string]any{"role": "system", "content": p},
	}
	if ov, n := e.inlineImages("s", false, tn.StyleAnthropic, tn.BeforeLLMEvent{Messages: msgs}, nil); n != 0 || ov != nil {
		t.Fatalf("inlined into non-prompt messages: %d", n)
	}
	base := &tn.LLMOverride{Messages: []any{map[string]any{"role": "user", "content": p}}}
	ov, n := e.inlineImages("s", false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: msgs}, base)
	if n != 1 || ov == base || len(ov.Messages) != 1 {
		t.Fatalf("override messages not used: n=%d", n)
	}
	if _, isStr := base.Messages[0].(map[string]any)["content"].(string); !isStr {
		t.Fatal("the caller's override was modified")
	}
}

func TestInlineForSkipsACPAndExec(t *testing.T) {
	p := writeImg(t, filepath.Join(t.TempDir(), "q.png"), imgBytes(t, "png", 3, 3))
	ev := tn.BeforeLLMEvent{Messages: []any{map[string]any{"role": "user", "content": p}}}
	e := &Toolnexus{}
	if ov := e.inlineFor("s", Provider{Style: tn.StyleAnthropic}, ev, nil); ov != nil {
		t.Fatal("an image nobody named was attached")
	}
	named(e, "s", p)
	if ov := e.inlineFor("s", Provider{ACP: []string{"agent"}}, ev, nil); ov == nil || ov.Send != nil || strings.Contains(fmt.Sprint(ov.Messages), "image_url") {
		t.Fatal("ACP agent got inlined images")
	}
	if ov := e.inlineFor("s", Provider{Exec: []string{"cli"}}, ev, nil); ov != nil {
		t.Fatal("exec provider got inlined images")
	}
	if ov := e.inlineFor("s", Provider{Style: tn.StyleAnthropic}, ev, nil); ov == nil {
		t.Fatal("API provider got no image")
	}
	if n, _ := e.inlineNow.Load("s"); n != 1 {
		t.Fatalf("inlineNow = %v", n)
	}
}

func TestImageBlockDialects(t *testing.T) {
	part := tn.ContentPart{MimeType: "image/png", Data: "QUJD"}
	a, _ := json.Marshal(imageBlock(tn.StyleAnthropic, part))
	o, _ := json.Marshal(imageBlock(tn.StyleOpenAI, part))
	if !strings.Contains(string(a), `"media_type":"image/png"`) || !strings.Contains(string(a), `"type":"base64"`) {
		t.Errorf("anthropic: %s", a)
	}
	if !strings.Contains(string(o), `"url":"data:image/png;base64,QUJD"`) {
		t.Errorf("openai: %s", o)
	}
}

// --- repair ---------------------------------------------------------------

func TestMentionsMedia(t *testing.T) {
	for body, want := range map[string]bool{
		"Could not process image":           true,
		"invalid media_type":                true,
		"PDF too large":                     true,
		"unsupported MIME":                  true,
		"invalid file_data in content part": true,
		"tools.0.input_schema: invalid type in file fake_tool.json": false,
		"unexpected field 'profile' in request file":                false,
		"messages: text content blocks must be non-empty":           false,
		"max_tokens: too large":                                     false,
		"":                                                          false,
	} {
		if mentionsMedia(body) != want {
			t.Errorf("mentionsMedia(%q) = %v", body, !want)
		}
	}
}

func TestStripBinaryNestedAndPure(t *testing.T) {
	msgs := jsonMsgs(t, `[
	 {"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:x"}},{"type":"input_audio","input_audio":{}}]},
	 {"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{}},{"type":"document","source":{}}]}]},
	 {"role":"assistant","content":[{"type":"tool_use","input":{"type":"image","note":"tool input stays"}}]},
	 {"role":"user","content":"plain"}
	]`)
	before := string(mustJSON(msgs))
	out, n := stripBinary(msgs)
	if n != 4 {
		t.Fatalf("stripped %d, want 4", n)
	}
	if string(mustJSON(msgs)) != before {
		t.Fatal("input changed")
	}
	s := string(mustJSON(out))
	if strings.Contains(s, "data:x") || strings.Count(s, removedNote) != 4 || !strings.Contains(s, "tool input stays") {
		t.Fatalf("out: %s", s)
	}
	if out, n := stripBinary(nil); n != 0 || len(out) != 0 {
		t.Fatal("nil history")
	}
}

func TestRejectedStatuses(t *testing.T) {
	for st, want := range map[int]bool{400: true, 413: true, 415: true, 422: true, 401: false, 403: false, 429: false, 500: false, 529: false} {
		_, ok := rejected(&tn.ProviderError{Status: st, Body: "bad image"})
		if ok != want {
			t.Errorf("status %d: rejected=%v", st, ok)
		}
	}
	if _, ok := rejected(fmt.Errorf("plain")); ok {
		t.Error("plain errors are not rejections")
	}
	if _, ok := rejected(fmt.Errorf("wrapped: %w", &tn.ProviderError{Status: 400, Body: "x"})); !ok {
		t.Error("wrapped provider error not seen")
	}
}

func TestRepairAfterRejectPassesOtherErrorsThrough(t *testing.T) {
	e := &Toolnexus{store: tn.NewInMemoryConversationStore()}
	orig := &tn.ProviderError{Status: 429, Body: "slow down"}
	if err := e.repairAfterReject("s", Provider{}, nil, orig); err != orig {
		t.Fatalf("got %v", err)
	}
	if e.noInline("s") {
		t.Fatal("a rate limit must not turn images off")
	}
}
