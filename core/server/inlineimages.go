package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Images a person names in a prompt (a pasted screenshot is saved to a file and
// its path typed into the prompt) are sent to API providers as image blocks,
// resized, at request time. The prompt keeps the path too, so an ACP agent
// or a CLI can open the file itself; an ACP agent that takes images gets the
// newest prompt's as image blocks too. Toolnexus saves the request as sent, so
// the stored prompt then holds the image and it is not encoded again. The
// encoding is deterministic and cached by file, so the same history gives
// the same bytes and the prompt cache holds.

const (
	// maxInlineImages per request; older ones stay as their path, which the
	// model can still open with read.
	maxInlineImages = 20
	// maxInlineSource: bigger files are not read into memory at all.
	maxInlineSource = 30 << 20
)

var (
	// quotedImageRe: a path in quotes, which may hold spaces ("/tmp/my shot.png").
	// It may start with @ or be a file:// URL, as the bare one below.
	quotedImageRe = regexp.MustCompile(`(?i)["']@?(?:file://(?:localhost)?)?((?:/|~/|[A-Za-z]:\\)[^"'\n]*?\.(?:png|jpe?g|gif|webp))["']`)
	// apostropheImageRe: a path in double quotes that has an apostrophe in it.
	apostropheImageRe = regexp.MustCompile(`(?i)"@?(?:file://(?:localhost)?)?((?:/|~/|[A-Za-z]:\\)[^"\n]*?\.(?:png|jpe?g|gif|webp))"`)
	// promptImageRe: a bare path, up to the first space. Terminals and
	// multiplexers paste a saved screenshot as "@/path" or "file:///path".
	promptImageRe = regexp.MustCompile(`(?i)(?:^|[\s(\[])@?(?:file://(?:localhost)?)?((?:/|~/|[A-Za-z]:\\)[^\s"'()\[\]]*?\.(?:png|jpe?g|gif|webp))\b`)
)

// promptImagePaths returns the image files a prompt names that exist and are
// small enough to send, in order of appearance, once each.
func promptImagePaths(text string) []string {
	var out []string
	for _, f := range promptImageFiles(text) {
		if f.size <= maxInlineSource {
			out = append(out, f.path)
		}
	}
	return out
}

type imageFile struct {
	path string
	size int64
}

// promptImageFiles is promptImagePaths before the size limit.
func promptImageFiles(text string) []imageFile {
	type hit struct {
		at   int
		path string
	}
	var hits []hit
	for _, re := range []*regexp.Regexp{quotedImageRe, apostropheImageRe, promptImageRe} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			hits = append(hits, hit{m[2], text[m[2]:m[3]]})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	var out []imageFile
	seen := map[string]bool{}
	for _, h := range hits {
		p := h.path
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = home + p[1:]
			}
		}
		st, err := os.Stat(p)
		if err != nil { // a file:// URL has its spaces as %20
			if d, derr := url.PathUnescape(p); derr == nil && d != p {
				p = d
				st, err = os.Stat(p)
			}
		}
		if err != nil || !st.Mode().IsRegular() || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, imageFile{p, st.Size()})
	}
	return out
}

// noteImages tells the user, through notice, about every image prompt names
// that the model will not get as an image, and why. Nothing is dropped in
// silence: a pasted screenshot the model never saw looks like a bad answer.
// allowed are the files the prompt may carry (imagemarks.go).
func (e *Toolnexus) noteImages(session string, p Provider, prompt string, allowed []string, notice func(string)) {
	if notice == nil {
		return
	}
	var files []imageFile
	var others []string
	for _, f := range promptImageFiles(prompt) {
		if slices.Contains(allowed, realPath(f.path)) {
			files = append(files, f)
		} else {
			others = append(others, filepath.Base(f.path))
		}
	}
	if len(others) > 0 {
		notice(fmt.Sprintf("%s: not sent as an image, because you did not name it yourself in this session. The model gets the path only.", strings.Join(others, ", ")))
	}
	if len(files) == 0 {
		return
	}
	n := "The image in this prompt was"
	if len(files) > 1 {
		n = fmt.Sprintf("The %d images in this prompt were", len(files))
	}
	switch {
	case len(p.Exec) > 0 || len(p.ACP) > 0 && !e.acpTakesImages(p):
		notice(fmt.Sprintf("%s not sent as an image: %s takes text only, so it gets the file path and has to open the file itself.", n, p.label()))
		return
	case e.noInline(session):
		notice(fmt.Sprintf("%s not sent: %s refused images earlier in this session, so it gets the file path only. Another model may take them.", n, p.label()))
		return
	}
	sent := 0
	for _, f := range files {
		name := filepath.Base(f.path)
		if f.size > maxInlineSource {
			notice(fmt.Sprintf("%s was not sent as an image: it is %d MB, over the %d MB limit. The model gets its path only.", name, f.size>>20, maxInlineSource>>20))
		} else if _, ok := e.images.get(f.path); !ok {
			notice(fmt.Sprintf("%s was not sent as an image: it could not be read as one (damaged, or another format). The model gets its path only.", name))
		} else if sent++; sent > maxInlineImages {
			notice(fmt.Sprintf("%s was not sent as an image: a request carries at most %d. The model gets its path only.", name, maxInlineImages))
		}
	}
}

type inlined struct {
	mod  time.Time
	size int64
	part tn.ContentPart // ready to send; Data "" = not an image
}

// imageCache holds encoded images by path, for the life of the server.
type imageCache struct {
	mu sync.Mutex
	m  map[string]inlined
}

func (c *imageCache) get(path string) (tn.ContentPart, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return tn.ContentPart{}, false
	}
	c.mu.Lock()
	if v, ok := c.m[path]; ok && v.mod.Equal(st.ModTime()) && v.size == st.Size() {
		c.mu.Unlock()
		return v.part, v.part.Data != ""
	}
	c.mu.Unlock()
	part := encodeImageFile(path)
	c.mu.Lock()
	if c.m == nil || len(c.m) > 256 {
		c.m = map[string]inlined{}
	}
	c.m[path] = inlined{mod: st.ModTime(), size: st.Size(), part: part}
	c.mu.Unlock()
	return part, part.Data != ""
}

func encodeImageFile(path string) tn.ContentPart {
	raw, err := os.ReadFile(path)
	if err != nil {
		return tn.ContentPart{}
	}
	// The type comes from the bytes, not the name: a JPEG saved as .png sent
	// as image/png is refused by the provider.
	_, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return tn.ContentPart{} // named .png but not an image: never send it
	}
	mime := "image/" + format
	if r, ok := shrinkBytes(raw, mime); ok {
		raw, mime = r.data, r.mime
	} else if mime != "image/png" && mime != "image/jpeg" {
		return tn.ContentPart{} // undecodable, or a format we would send unconverted
	} else if _, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
		return tn.ContentPart{} // a header that decodes but a body that does not (truncated file): never send it
	}
	return tn.ContentPart{Type: tn.PartImage, MimeType: mime, Data: base64.StdEncoding.EncodeToString(raw)}
}

// partStyle asks for images as toolnexus's own part shape, not a provider's.
// The freehand harness builds the request from its transcript and reads
// images only in that shape or Anthropic's: an OpenAI image_url block lost
// its image there without a word.
const partStyle tn.ClientStyle = "part"

// imageStyle is the shape session's images are given in.
func (e *Toolnexus) imageStyle(session string, p Provider) tn.ClientStyle {
	if h, _ := e.harnessFor(session, p); h == HarnessFreehand {
		return partStyle
	}
	return p.Style
}

// shapeFor is the shape for the images of a message with these blocks. For
// Anthropic that is toolnexus's own part shape when the message holds nothing
// but text and images: toolnexus takes such a list for its parts, writes
// Anthropic's blocks from it, and fails the turn on an image that already is
// one. A list with anything else, as a tool result, goes out as it is.
func shapeFor(style tn.ClientStyle, blocks []any) tn.ClientStyle {
	if style != tn.StyleAnthropic {
		return style
	}
	for _, b := range blocks {
		m, _ := b.(map[string]any)
		switch m["type"] {
		case "text", "image", "image_url":
		default:
			return style
		}
	}
	return partStyle
}

// imageBlock is the request block for an image in the provider's dialect.
func imageBlock(style tn.ClientStyle, p tn.ContentPart) map[string]any {
	if style == partStyle {
		b := map[string]any{"type": "image"}
		for k, v := range map[string]string{"mimeType": p.MimeType, "data": p.Data, "url": p.URL} {
			if v != "" {
				b[k] = v
			}
		}
		return b
	}
	if style == tn.StyleAnthropic {
		if p.Data != "" {
			return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": p.MimeType, "data": p.Data}}
		}
		return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": p.URL}}
	}
	u := p.URL
	if p.Data != "" {
		mime := p.MimeType
		if mime == "" {
			mime = "image/png"
		}
		u = "data:" + mime + ";base64," + p.Data
	}
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}}
}

// parseDataURL splits "data:<mime>;base64,<data>" into mime and data.
func parseDataURL(u string) (mime, data string, ok bool) {
	if !strings.HasPrefix(u, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(u, "data:")
	meta, payload, found := strings.Cut(rest, ",")
	if !found || payload == "" {
		return "", "", false
	}
	if !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	mime = strings.TrimSuffix(meta, ";base64")
	if mime == "" {
		mime = "image/png"
	}
	return mime, payload, true
}

// normalizeImageBlock converts an image block stored in another provider's wire
// dialect (or canonical part shape) into style's dialect. If the block is
// malformed (carries neither data nor url), drop is true so it is removed
// rather than failing the request; the prompt text still carries the file path.
func normalizeImageBlock(style tn.ClientStyle, m map[string]any) (repl any, changed, drop bool) {
	kind, _ := m["type"].(string)
	switch kind {
	case "image":
		var mime, data, url string
		hasAnthropicSource := false
		if src, ok := m["source"].(map[string]any); ok {
			hasAnthropicSource = true
			mime, _ = src["media_type"].(string)
			data, _ = src["data"].(string)
			url, _ = src["url"].(string)
		} else {
			mime, _ = m["mimeType"].(string)
			data, _ = m["data"].(string)
			url, _ = m["url"].(string)
		}
		if data == "" && url == "" {
			return nil, true, true
		}
		if hasAnthropicSource == (style == tn.StyleAnthropic) && style != tn.StyleOpenAI {
			return m, false, false // already in style's shape
		}
		return imageBlock(style, tn.ContentPart{Type: tn.PartImage, MimeType: mime, Data: data, URL: url}), true, false

	case "image_url":
		iu, _ := m["image_url"].(map[string]any)
		u, _ := iu["url"].(string)
		if u == "" {
			return nil, true, true
		}
		if style != tn.StyleAnthropic && style != partStyle {
			return m, false, false
		}
		if mime, data, ok := parseDataURL(u); ok {
			return imageBlock(style, tn.ContentPart{Type: tn.PartImage, MimeType: mime, Data: data}), true, false
		}
		if strings.HasPrefix(u, "data:") {
			return nil, true, true
		}
		return imageBlock(style, tn.ContentPart{Type: tn.PartImage, URL: u}), true, false
	}
	return m, false, false
}

// normalizeMessageImages rewrites any image blocks in a content slice to match
// style, dropping malformed ones. Returns the new slice and whether it changed.
func normalizeMessageImages(style tn.ClientStyle, blocks []any) ([]any, bool) {
	changed := false
	for _, b := range blocks {
		if m, ok := b.(map[string]any); ok {
			if _, ch, _ := normalizeImageBlock(style, m); ch {
				changed = true
				break
			}
		}
	}
	if !changed {
		return blocks, false
	}
	out := make([]any, 0, len(blocks))
	for _, b := range blocks {
		m, ok := b.(map[string]any)
		if !ok {
			out = append(out, b)
			continue
		}
		repl, _, drop := normalizeImageBlock(style, m)
		if drop {
			continue
		}
		out = append(out, repl)
	}
	if len(out) == 0 {
		out = []any{map[string]any{"type": "text", "text": removedNote}}
	}
	return out, true
}

// inlineImages adds image blocks after the text of every user prompt marked
// as carrying images (imagemarks.go), newest prompts first, up to
// maxInlineImages, unless noNew. It also
// converts any existing image blocks in history to style's wire dialect (e.g.
// after switching providers) and drops malformed image blocks. It returns the
// override to send and how many images it added.
func (e *Toolnexus) inlineImages(session string, noNew bool, style tn.ClientStyle, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) (*tn.LLMOverride, int) {
	msgs := ev.Messages
	if ov != nil && ov.Messages != nil {
		msgs = ov.Messages
	}
	var out []any
	if s, ok := e.stampImages(session, msgs); ok {
		msgs, out = s, slices.Clone(s)
	}
	budget, added := maxInlineImages, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		if blocks, isArr := m["content"].([]any); isArr {
			if norm, changed := normalizeMessageImages(shapeFor(style, blocks), blocks); changed {
				if out == nil {
					out = append([]any(nil), msgs...)
				}
				cp := make(map[string]any, len(m))
				for k, v := range m {
					cp[k] = v
				}
				cp["content"] = norm
				out[i] = cp
			}
		}
		if noNew || budget == 0 || m["role"] != "user" {
			continue
		}
		text, ok := loneText(m["content"])
		if !ok { // a plain string is not known to be the user's
			continue
		}
		allowed := e.markedImages(session, text)
		if len(allowed) == 0 {
			continue
		}
		var blocks []any
		for _, p := range promptImagePaths(text) {
			if budget == 0 {
				break
			}
			if !slices.Contains(allowed, realPath(p)) {
				continue
			}
			if part, ok := e.images.get(p); ok {
				blocks = append(blocks, imageBlock(shapeFor(style, nil), part)) // next to text only
				budget--
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if out == nil {
			out = append([]any(nil), msgs...)
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["content"] = append([]any{map[string]any{"type": "text", "text": text}}, blocks...)
		out[i] = cp
		added += len(blocks)
	}
	if out == nil {
		return ov, 0
	}
	if ov == nil {
		return &tn.LLMOverride{Messages: out}, added
	}
	c := *ov
	c.Messages = out
	return &c, added
}

// acpTakesImages reports whether the ACP agent behind p said it accepts
// image blocks. False until it has been started.
func (e *Toolnexus) acpTakesImages(p Provider) bool {
	v, _ := e.acpImages.Load(p.Ref)
	return v == true
}

// learnACPImages keeps what a started agent said it accepts. Toolnexus holds
// that in an unexported field and has no accessor, so it is read by name; a
// toolnexus that renames it reads as "text only", which the user is told.
func (e *Toolnexus) learnACPImages(p Provider, acp *tn.ACPClient) {
	if acp == nil {
		return
	}
	f := reflect.ValueOf(acp).Elem().FieldByName("promptCaps")
	if f.Kind() == reflect.Struct {
		f = f.FieldByName("Image")
	}
	e.acpImages.Store(p.Ref, f.Kind() == reflect.Bool && f.Bool())
}

// inlineACP adds the newest prompt's images for an ACP agent. They are sent
// for this call only (Send): the agent keeps its own transcript, so history
// must not carry them again on every later turn.
func (e *Toolnexus) inlineACP(session string, p Provider, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	msgs := ev.Messages
	if ov != nil && ov.Messages != nil {
		msgs = ov.Messages
	}
	if s, ok := e.stampImages(session, msgs); ok { // for an API model picked later
		c := tn.LLMOverride{}
		if ov != nil {
			c = *ov
		}
		c.Messages, msgs, ov = s, s, &c
	}
	last := len(msgs) - 1
	if last < 0 || !e.acpTakesImages(p) {
		return ov
	}
	// The in-process client speaks the OpenAI message shape. A refusal by an
	// API model says nothing about the agent, so noInline is not asked.
	one, n := e.inlineImages(session, false, tn.StyleOpenAI, tn.BeforeLLMEvent{Messages: msgs[last:]}, nil)
	if n == 0 {
		return ov
	}
	c := tn.LLMOverride{}
	if ov != nil {
		c = *ov
	}
	c.Send = append(append([]any(nil), msgs[:last]...), one.Messages...)
	return &c
}

// inlineFor runs inlineImages for an API provider and records how many
// images the request carries. An ACP agent gets the newest prompt's images
// if it takes them; CLIs get the path as typed.
func (e *Toolnexus) inlineFor(session string, p Provider, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	return e.inlineAs(e.imageStyle(session, p), session, p, ev, ov)
}

// inlineAs is inlineFor with the images' shape given.
func (e *Toolnexus) inlineAs(style tn.ClientStyle, session string, p Provider, ev tn.BeforeLLMEvent, ov *tn.LLMOverride) *tn.LLMOverride {
	if len(p.Exec) > 0 {
		return ov
	}
	if len(p.ACP) > 0 {
		return e.inlineACP(session, p, ev, ov)
	}
	ov, n := e.inlineImages(session, e.noInline(session), style, ev, ov)
	if e.inputCompressOn() {
		msgs := ev.Messages
		if ov != nil && ov.Messages != nil {
			msgs = ov.Messages
		}
		if agedMsgs, aged := ageOldImages(msgs, e.imageAgeTurns()); aged > 0 {
			e.diet.mu.Lock()
			e.diet.agedImages += aged
			e.diet.mu.Unlock()
			if ov == nil {
				ov = &tn.LLMOverride{Messages: agedMsgs}
			} else {
				c := *ov
				c.Messages = agedMsgs
				ov = &c
			}
		}
	}
	e.inlineNow.Store(session, n)
	return ov
}

// Inlining is switched off for a session whose provider rejected a request
// that carried inlined images (a model without vision, or an image it cannot
// read); the paths stay in the prompt. Picking a model turns it on again.
func (e *Toolnexus) noInline(session string) bool {
	_, off := e.inlineOff.Load(session)
	return off
}

// decodable reports whether raw is an image Go can read.
func decodable(raw []byte) (image.Config, bool) {
	c, _, err := image.DecodeConfig(bytes.NewReader(raw))
	return c, err == nil
}
