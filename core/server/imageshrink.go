package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // decoders for the formats read can return
	"image/jpeg"
	"image/png"
	"math"

	tn "github.com/muthuishere/toolnexus/golang"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// maxImageSide is the longest edge sent to a model; providers resize
	// anything larger themselves (Anthropic: 1568 px), so more only costs
	// upload time and tokens.
	maxImageSide = 1568
	// maxImagePixels caps the area too. Anthropic bills about w*h/750 tokens
	// per image and documents ~1.15 megapixels as the size that is not
	// resized again, so a 1568x1568 square (2.4 MP, ~3300 tokens) is cut to
	// about 1070x1070 (~1500 tokens) with no loss the model would have seen.
	maxImagePixels = 1_150_000
	// maxImageBytes is the encoded budget per image. PNG is kept when it fits
	// (sharp text in screenshots); otherwise JPEG at falling quality.
	maxImageBytes = 1 << 20
)

// jpegQualities are tried in order until the image fits maxImageBytes.
var jpegQualities = []int{85, 75, 60, 45}

// shrinkingRead wraps a read tool so image files come back small: scaled to
// maxImageSide and re-encoded. Text and other files pass through unchanged.
func shrinkingRead(t tn.Tool) tn.Tool {
	run := t.Execute
	t.Execute = func(args map[string]any, ctx *tn.ToolContext) (tn.ToolResult, error) {
		res, err := run(args, ctx)
		if err != nil {
			return res, err
		}
		for i, p := range res.Parts {
			if p.Type != tn.PartImage || p.Data == "" {
				continue
			}
			if q, note, ok := shrinkImage(p); ok {
				res.Parts[i] = q
				res.Output += " " + note
			}
		}
		return res, nil
	}
	return t
}

// shrinkImage returns the smaller form of an image part, or ok=false when the
// image is already small enough or cannot be decoded (it is then sent as is).
func shrinkImage(p tn.ContentPart) (tn.ContentPart, string, bool) {
	raw, err := base64.StdEncoding.DecodeString(p.Data)
	if err != nil {
		return p, "", false
	}
	r, ok := shrinkBytes(raw, p.MimeType)
	if !ok {
		return p, "", false
	}
	q := tn.ContentPart{Type: tn.PartImage, MimeType: r.mime, Data: base64.StdEncoding.EncodeToString(r.data)}
	return q, r.note(len(raw)), true
}

type shrunk struct {
	data         []byte
	mime         string
	w, h, nw, nh int
}

func (r shrunk) note(was int) string {
	return fmt.Sprintf("[resized %dx%d, %d KB → %dx%d, %d KB]", r.w, r.h, was/1024, r.nw, r.nh, len(r.data)/1024)
}

// fitSize returns w x h scaled down (never up) so the long edge is at most
// maxImageSide and the area at most maxImagePixels.
func fitSize(w, h int) (int, int) {
	s := 1.0
	if long := max(w, h); long > maxImageSide {
		s = float64(maxImageSide) / float64(long)
	}
	if a := float64(w) * float64(h) * s * s; a > maxImagePixels {
		s *= math.Sqrt(maxImagePixels / a)
	}
	if s >= 1 {
		return w, h
	}
	return max(int(float64(w)*s), 1), max(int(float64(h)*s), 1)
}

// shrinkBytes scales and re-encodes an image to fit the limits above.
// ok=false: it already fits as PNG or JPEG, or it cannot be decoded.
func shrinkBytes(raw []byte, mime string) (shrunk, bool) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return shrunk{}, false
	}
	b := img.Bounds()
	r := shrunk{w: b.Dx(), h: b.Dy()}
	r.nw, r.nh = fitSize(r.w, r.h)
	resize := r.nw != r.w || r.nh != r.h
	if !resize && len(raw) <= maxImageBytes && (mime == "image/png" || mime == "image/jpeg") {
		return shrunk{}, false
	}
	if resize {
		dst := image.NewRGBA(image.Rect(0, 0, r.nw, r.nh))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
		img = dst
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return shrunk{}, false
	}
	r.data, r.mime = out.Bytes(), "image/png"
	if out.Len() > maxImageBytes { // photos and dense pages: JPEG is far smaller
		flat := image.NewRGBA(img.Bounds())
		draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(flat, flat.Bounds(), img, img.Bounds().Min, draw.Over)
		for _, q := range jpegQualities {
			var j bytes.Buffer
			if err := jpeg.Encode(&j, flat, &jpeg.Options{Quality: q}); err != nil {
				return shrunk{}, false
			}
			r.data, r.mime = j.Bytes(), "image/jpeg"
			if j.Len() <= maxImageBytes {
				break
			}
		}
	}
	if len(r.data) >= len(raw) && !resize && (mime == "image/png" || mime == "image/jpeg") {
		return shrunk{}, false // re-encoding did not help
	}
	return r, true
}
