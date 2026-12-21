package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptTextSavesImage(t *testing.T) {
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	img, _ := json.Marshal(map[string]string{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(buf.Bytes())})
	bad, _ := json.Marshal(map[string]string{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("not an image"))})
	txt, _ := json.Marshal(map[string]string{"type": "text", "text": "what is this"})

	out, images, _ := promptText("", []json.RawMessage{txt, img, bad})
	lines := strings.Split(out, "\n\n")
	if len(lines) != 2 || lines[0] != "what is this" {
		t.Fatalf("prompt = %q (a corrupt image must be dropped)", out)
	}
	defer os.Remove(lines[1])
	if len(images) != 1 || filepath.Base(images[0]) != filepath.Base(lines[1]) {
		t.Fatalf("images %q, want the saved one", images)
	}
	got, err := os.ReadFile(lines[1])
	if err != nil || !bytes.Equal(got, buf.Bytes()) {
		t.Fatalf("saved image at %q: %v", lines[1], err)
	}
}

// An image the user's text mentions is named by its full path; the same words
// in an embedded file are not the user's.
func TestPromptTextAttachesMentions(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.png")
	os.WriteFile(filepath.Join(dir, "shot.png"), []byte("x"), 0o600)
	os.WriteFile(other, []byte("x"), 0o600)
	txt, _ := json.Marshal(map[string]string{"type": "text", "text": "see @shot.png and @gone.png"})
	res, _ := json.Marshal(map[string]any{"type": "resource", "resource": map[string]string{"uri": "file:///n.md", "text": "@shot.png @lost.png " + other}})
	out, images, notes := promptText(dir, []json.RawMessage{txt, res})
	if !strings.HasPrefix(out, "see @"+filepath.Join(dir, "shot.png")+" and @gone.png\n\n") || !strings.Contains(out, "\n@shot.png @lost.png "+other+"\n") {
		t.Fatalf("prompt %q", out)
	}
	if len(images) != 1 || filepath.Base(images[0]) != "shot.png" {
		t.Fatalf("images %q, want only the one the user named", images)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "@gone.png") {
		t.Fatalf("notes %q", notes)
	}
}

// A karya ask offers the editor exactly the answers it carries: a one-time
// ask never gains an allow_always option (#17).
func TestPermOptionsNeverBroaden(t *testing.T) {
	tests := []struct {
		name    string
		options []string
		want    []string // option ids, in order
	}{
		{"no options: full set", nil, []string{"allow_once", "allow_always", "reject_once"}},
		{"full permission", []string{"yes", "always", "no"}, []string{"allow_once", "allow_always", "reject_once"}},
		{"one-time ask", []string{"yes", "no"}, []string{"allow_once", "reject_once"}},
		{"single once", []string{"yes"}, []string{"allow_once"}},
		{"single always", []string{"always"}, []string{"allow_always"}},
		{"question", []string{"fake-red", "fake-blue"}, []string{"opt-0", "opt-1"}},
	}
	for _, tc := range tests {
		opts, answers := permOptions(tc.options)
		var got []string
		for _, o := range opts {
			got = append(got, o.OptionID)
			if o.Kind == "allow_always" && answers[o.OptionID] != "always" {
				t.Errorf("%s: %s is allow_always but answers %q", tc.name, o.OptionID, answers[o.OptionID])
			}
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: options %v, want %v", tc.name, got, tc.want)
		}
	}
}
