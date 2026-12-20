package ui

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Images are drawn with upper-half blocks: each cell shows two pixels, the
// top one as the foreground colour and the bottom one as the background. That
// keeps an image as ordinary transcript lines, so it scrolls, wraps and
// redraws like text in any truecolor terminal.

const (
	maxImageCols = 64
	maxImageRows = 24
)

var imagePathRe = regexp.MustCompile("(?i)[^\\s\"'`()<>\\[\\]]+\\.(?:png|jpe?g|gif)\\b")

// imagePaths returns the existing image files named in s, in order, once each.
func imagePaths(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range imagePathRe.FindAllString(s, -1) {
		p := m
		if strings.HasPrefix(p, "~/") {
			if h, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(h, p[2:])
			}
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if seen[p] {
			continue
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

type imgKey struct {
	path  string
	width int
}

var (
	imgMu    sync.Mutex
	imgCache = map[imgKey][]string{}
)

// imageLines renders the image at path to fit width columns. It returns nil
// for anything it cannot decode.
func imageLines(path string, width int) []string {
	k := imgKey{path, width}
	imgMu.Lock()
	if l, ok := imgCache[k]; ok {
		imgMu.Unlock()
		return l
	}
	imgMu.Unlock()
	l := renderImage(path, width)
	imgMu.Lock()
	imgCache[k] = l
	imgMu.Unlock()
	return l
}

func renderImage(path string, width int) []string {
	var r io.Reader
	if isURL(path) {
		data, ok := remoteImage(path)
		if !ok {
			return nil
		}
		r = bytes.NewReader(data)
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		r = f
	}
	img, _, err := image.Decode(r)
	if err != nil {
		return nil
	}
	b := img.Bounds()
	if b.Dx() == 0 || b.Dy() == 0 {
		return nil
	}
	cols := width - 4
	if cols > maxImageCols {
		cols = maxImageCols
	}
	if cols < 4 {
		return nil
	}
	// Terminal cells are about twice as tall as wide; one cell = 1x2 pixels,
	// so pixel rows = cols * aspect keeps the shape.
	rows := cols * b.Dy() / b.Dx() / 2
	if rows > maxImageRows {
		rows = maxImageRows
		cols = rows * 2 * b.Dx() / b.Dy()
	}
	if rows < 1 {
		rows = 1
	}
	at := func(x, y int) (uint32, uint32, uint32) {
		// box-average the source region for this sample
		x0, x1 := b.Min.X+x*b.Dx()/cols, b.Min.X+(x+1)*b.Dx()/cols
		y0, y1 := b.Min.Y+y*b.Dy()/(rows*2), b.Min.Y+(y+1)*b.Dy()/(rows*2)
		if x1 <= x0 {
			x1 = x0 + 1
		}
		if y1 <= y0 {
			y1 = y0 + 1
		}
		var r, g, bl, n uint32
		step := 1 + (x1-x0)*(y1-y0)/64 // cap work on big images
		i := 0
		for yy := y0; yy < y1; yy++ {
			for xx := x0; xx < x1; xx++ {
				if i%step == 0 {
					cr, cg, cb, _ := img.At(xx, yy).RGBA()
					r, g, bl, n = r+cr>>8, g+cg>>8, bl+cb>>8, n+1
				}
				i++
			}
		}
		return r / n, g / n, bl / n
	}
	lines := make([]string, 0, rows+1)
	for y := 0; y < rows; y++ {
		var sb strings.Builder
		sb.WriteString("    ")
		for x := 0; x < cols; x++ {
			tr, tg, tb := at(x, 2*y)
			br, bg, bb := at(x, 2*y+1)
			fmt.Fprintf(&sb, "\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀", tr, tg, tb, br, bg, bb)
		}
		sb.WriteString("\x1b[0m")
		lines = append(lines, sb.String())
	}
	lines = append(lines, dim.Render(fmt.Sprintf("    %s  %dx%d", filepath.Base(path), b.Dx(), b.Dy())))
	return lines
}

// withImages appends the rendered images named in s below lines.
func withImages(lines []string, s string, width int) []string {
	for _, p := range imagePaths(s) {
		if il := imageLines(p, width); il != nil {
			lines = append(lines, il...)
		}
	}
	return lines
}

func isURL(s string) bool { return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") }

// Remote images are fetched in the background. Until one lands the caller
// gets ok=false; when it lands ImageReady fires so the UI can redraw.
var (
	remoteMu   sync.Mutex
	remoteData = map[string][]byte{} // nil value = fetch failed or in flight
	ImageReady = make(chan struct{}, 1)
)

const maxRemoteImage = 10 << 20

func remoteImage(url string) ([]byte, bool) {
	remoteMu.Lock()
	defer remoteMu.Unlock()
	if d, seen := remoteData[url]; seen {
		return d, d != nil
	}
	remoteData[url] = nil
	go func() {
		c := http.Client{Timeout: 15 * time.Second}
		resp, err := c.Get(url)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return
		}
		d, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteImage))
		if err != nil || len(d) == 0 {
			return
		}
		remoteMu.Lock()
		remoteData[url] = d
		remoteMu.Unlock()
		imgMu.Lock()
		for k := range imgCache {
			if k.path == url {
				delete(imgCache, k)
			}
		}
		imgMu.Unlock()
		select {
		case ImageReady <- struct{}{}:
		default:
		}
	}()
	return nil, false
}

// mdImageRe matches markdown images: ![alt](target "title").
var mdImageRe = regexp.MustCompile(`!\[([^\]]*)\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)

// mdTarget resolves a markdown image target to a URL or an existing file.
func mdTarget(t string) string {
	if isURL(t) {
		return t
	}
	t = strings.TrimPrefix(t, "file://")
	if ps := imagePaths(t); len(ps) == 1 {
		return ps[0]
	}
	return ""
}
