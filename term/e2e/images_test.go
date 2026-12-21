//go:build !windows

package e2e

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// seenRequest is what the fake API got in one call.
type seenRequest struct {
	text   string        // every text in the request, joined
	images []image.Point // size of each inlined image
	bytes  []int         // decoded size of each inlined image
}

// visionAPI is an OpenAI-style model that records each request. reject, when
// it returns a non-empty body, fails the call with HTTP 400 and that body.
type visionAPI struct {
	mu     sync.Mutex
	reqs   []seenRequest
	reject func(seenRequest) string
	srv    *httptest.Server
}

func newVisionAPI(t *testing.T, reject func(seenRequest) string) *visionAPI {
	v := &visionAPI{reject: reject}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		json.Unmarshal(raw, &body)
		var sr seenRequest
		var texts []string
		for _, m := range body.Messages {
			switch c := m["content"].(type) {
			case string:
				texts = append(texts, c)
			case []any:
				for _, b := range c {
					bm, _ := b.(map[string]any)
					switch bm["type"] {
					case "text":
						texts = append(texts, fmt.Sprint(bm["text"]))
					case "image_url":
						u, _ := bm["image_url"].(map[string]any)["url"].(string)
						_, data, _ := strings.Cut(u, ";base64,")
						dec, err := base64.StdEncoding.DecodeString(data)
						if err != nil {
							t.Errorf("image is not base64: %.60s", u)
							continue
						}
						cfg, _, err := image.DecodeConfig(bytes.NewReader(dec))
						if err != nil {
							t.Errorf("inlined image does not decode: %v", err)
						}
						sr.images = append(sr.images, image.Pt(cfg.Width, cfg.Height))
						sr.bytes = append(sr.bytes, len(dec))
					}
				}
			}
		}
		sr.text = strings.Join(texts, "\n")
		v.mu.Lock()
		v.reqs = append(v.reqs, sr)
		v.mu.Unlock()
		if v.reject != nil {
			if msg := v.reject(sr); msg != "" {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, msg)
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", fmt.Sprintf(`{"choices":[{"index":0,"delta":{"content":"saw %d image(s)."}}]}`, len(sr.images)))
	}))
	t.Cleanup(v.srv.Close)
	return v
}

// waitFor is the newest request whose text has sub, once there is one.
func (v *visionAPI) waitFor(t *testing.T, sub string) seenRequest {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		v.mu.Lock()
		for i := len(v.reqs) - 1; i >= 0; i-- {
			if strings.Contains(v.reqs[i].text, sub) {
				defer v.mu.Unlock()
				return v.reqs[i]
			}
		}
		v.mu.Unlock()
	}
	t.Fatalf("no request with %q", sub)
	return seenRequest{}
}

func (v *visionAPI) last(t *testing.T) seenRequest {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.reqs) == 0 {
		t.Fatal("the API got no request")
	}
	return v.reqs[len(v.reqs)-1]
}

func (v *visionAPI) config() string {
	b, _ := json.Marshal(map[string]any{"provider": map[string]any{
		"vision": map[string]any{"baseURL": v.srv.URL + "/v1", "key": "env:FAKE_KEY"}}})
	return string(b)
}

// bigPhoto writes a noisy w x h PNG (incompressible, like a photo).
func bigPhoto(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(7)
	for i := range img.Pix {
		seed = seed*1664525 + 1013904223
		img.Pix[i] = uint8(seed >> 24)
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	img.Set(0, 0, color.Black)
	p := filepath.Join(t.TempDir(), "screen shot.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	png.Encode(f, img)
	f.Close()
	return p
}

// A pasted image path reaches the API as one base64 image, resized to the
// limits, and the history keeps only the path (the next turn re-sends the
// same image, not a second copy in the transcript).
func TestPastedImageReachesAPIResized(t *testing.T) {
	api := newVisionAPI(t, nil)
	e := newEnv(t, api.config())
	pic := bigPhoto(t, 3200, 2400)
	dir, _ := filepath.EvalSymlinks(t.TempDir())

	r := e.runIn(dir, "vision/m1", fmt.Sprintf("what is in %q", pic))
	want(t, r, "saw 1 image(s).")
	got := api.last(t)
	sz := got.images[0]
	if max(sz.X, sz.Y) > 1568 || sz.X*sz.Y > 1_152_000 || got.bytes[0] > 1<<20 {
		t.Fatalf("image sent at %v, %d bytes: over the limits", sz, got.bytes[0])
	}
	if !strings.Contains(got.text, pic) {
		t.Fatalf("the prompt lost the path: %q", got.text)
	}

	r = e.runIn(dir, "vision/m1", "-c", "and now?")
	want(t, r, "saw 1 image(s).")
}

// A model that refuses images: the first turn fails with a clear message,
// and the session keeps working without them; a new image is not sent, and
// the user is told.
func TestRefusedImageDoesNotPoisonSession(t *testing.T) {
	for _, h := range []string{"standard", "freehand", "codemode"} {
		t.Run(h, func(t *testing.T) {
			api := newVisionAPI(t, func(sr seenRequest) string {
				if len(sr.images) > 0 {
					return "Invalid content: this model does not support image input"
				}
				return ""
			})
			e := newEnv(t, api.config())
			pic := bigPhoto(t, 400, 300)
			dir, _ := filepath.EvalSymlinks(t.TempDir())

			r := e.runIn(dir, "vision/m1", "--harness", h, fmt.Sprintf("look at %q", pic))
			if r.Status == "ok" || !strings.Contains(r.Error, "stop attaching images") {
				t.Fatalf("status %s error %q", r.Status, r.Error)
			}
			r = e.runIn(dir, "vision/m1", "--harness", h, "-c", "hello again")
			want(t, r, "saw 0 image(s).")
			if r.Status != "ok" {
				t.Fatalf("second turn: %+v", r)
			}
			r = e.runIn(dir, "vision/m1", "--harness", h, "-c", fmt.Sprintf("and %q", pic))
			want(t, r, "saw 0 image(s).")
			if !strings.Contains(r.stderr, "refused images earlier") {
				t.Fatalf("the image was left out without a word: stderr %q", r.stderr)
			}
		})
	}
}

// Data the API rejects for no stated reason: the failed turn is dropped, so
// the next turn does not send it again.
func TestRejectedTurnIsNotResent(t *testing.T) {
	api := newVisionAPI(t, func(sr seenRequest) string {
		if strings.Contains(sr.text, "POISON") {
			return "invalid request"
		}
		return ""
	})
	e := newEnv(t, api.config())
	dir, _ := filepath.EvalSymlinks(t.TempDir())

	r := e.runIn(dir, "vision/m1", "POISON payload")
	if r.Status == "ok" || !strings.Contains(r.Error, "removed the failed turn") {
		t.Fatalf("status %s error %q", r.Status, r.Error)
	}
	r = e.runIn(dir, "vision/m1", "-c", "hello again")
	if r.Status != "ok" || strings.Contains(api.last(t).text, "POISON") {
		t.Fatalf("second turn: %+v; sent %q", r, api.last(t).text)
	}
}

// An editor talking to `karya acp` sends an image block; the model behind
// Karya receives it, resized, from the folder the editor named.
func TestACPImageReachesAPI(t *testing.T) {
	api := newVisionAPI(t, nil)
	e := newEnv(t, api.config())
	proj, _ := filepath.EvalSymlinks(t.TempDir())
	var pic bytes.Buffer
	raw, _ := os.ReadFile(bigPhoto(t, 2000, 2000))
	pic.Write(raw)

	cmd := exec.Command(e.bin, "acp")
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=vision/m1")
	in, _ := cmd.StdinPipe()
	outp, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		cmd.Process.Kill()
		cmd.Wait()
		e.stopServer(proj)
	})
	msgs := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(outp)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m map[string]any
			json.Unmarshal(sc.Bytes(), &m)
			msgs <- m
		}
		close(msgs)
	}()
	send := func(v any) { b, _ := json.Marshal(v); in.Write(append(b, '\n')) }
	reply := func(id float64) map[string]any {
		deadline := time.After(30 * time.Second)
		for {
			select {
			case m, ok := <-msgs:
				if !ok {
					t.Fatal("karya acp exited")
				}
				if v, _ := m["id"].(float64); v == id && m["method"] == nil {
					return m
				}
			case <-deadline:
				t.Fatalf("no reply to %v", id)
			}
		}
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	caps := reply(1)["result"].(map[string]any)["agentCapabilities"].(map[string]any)["promptCapabilities"].(map[string]any)
	if caps["image"] != true {
		t.Fatalf("karya acp does not offer images: %v", caps)
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": proj, "mcpServers": []any{}}})
	sid := reply(2)["result"].(map[string]any)["sessionId"].(string)
	send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": sid, "prompt": []any{
			map[string]any{"type": "text", "text": "what is this"},
			map[string]any{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(pic.Bytes())},
		}}})
	if r := reply(3); r["error"] != nil {
		t.Fatalf("prompt: %v", r["error"])
	}
	got := api.last(t)
	if len(got.images) != 1 || max(got.images[0].X, got.images[0].Y) > 1568 {
		t.Fatalf("API saw images %v", got.images)
	}
}
