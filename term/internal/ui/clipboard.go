package ui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// pastedPathMsg carries the path ctrl+v produced: a clipboard image saved to
// a file, or a file copied in Finder. Empty means the clipboard held neither.
type pastedPathMsg struct {
	token string // the "[Pasting #1…]" it takes the place of; "" = goes in at the cursor
	path  string
	text  string // clipboard text, when it held no image or file
	err   error
}

// clipboardTimeout ends a clipboard tool that hangs, so a paste always lands
// or says why it did not.
const clipboardTimeout = 10 * time.Second

// readClipboard is what ctrl+v reads; tests replace it.
var readClipboard = func() pastedPathMsg {
	p, err := clipboardPath(pasteDir())
	if p == "" && err == nil {
		return pastedPathMsg{text: clipboardText()}
	}
	return pastedPathMsg{path: p, err: err}
}

// pasteClipboard reads the clipboard off the UI loop: osascript and xclip can
// take a moment, and the composer must not freeze meanwhile. A placeholder
// marks the spot, so typing goes on around it.
func (m *Model) pasteClipboard() tea.Cmd {
	tok := m.pastes.pasting()
	m.comp.InsertString(tok)
	return func() tea.Msg {
		msg := readClipboard()
		msg.token = tok
		return msg
	}
}

// pasteDir is where pasted images go: per-user, so another account on the
// machine cannot read them.
func pasteDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("karya-%d", os.Getuid()), "paste")
}

// clipboardPath returns a path for what is on the clipboard: a copied file's
// own path, or a new PNG under dir holding a copied image. "" means neither.
func clipboardPath(dir string) (string, error) {
	switch runtime.GOOS {
	case "darwin":
		dst, err := newPastePath(dir)
		if err != nil {
			return "", err
		}
		// One osascript for all of it: each start costs tens of milliseconds.
		out, err := clipboardTool("osascript", "-e", fmt.Sprintf(readClipboardScript, dst))
		if err != nil {
			return "", fmt.Errorf("read the clipboard: %w", err)
		}
		kind, p, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
		switch kind {
		case "file":
			return p, nil
		case "image":
			return checkPNG(dst)
		}
		return "", nil
	case "linux":
		var data []byte
		if out, err := clipboardTool("wl-paste", "--type", "image/png"); err == nil && len(out) > 0 {
			data = out
		} else if out, err := clipboardTool("xclip", "-selection", "clipboard", "-t", "image/png", "-o"); err == nil && len(out) > 0 {
			data = out
		}
		if len(data) == 0 {
			return "", nil
		}
		dst, err := newPastePath(dir)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return "", err
		}
		return checkPNG(dst)
	}
	return "", nil
}

// readClipboardScript prints "file" and the path of a file copied in Finder,
// or "image" after saving a copied image to the given path, or "none". It
// asks whether a file is there first: AppleScript turns plain text into a
// file reference without complaint, and ctrl+v then pasted text as a path.
const readClipboardScript = `if (clipboard info for «class furl») is not {} then
	return "file" & linefeed & POSIX path of (the clipboard as «class furl»)
end if
try
	set d to the clipboard as «class PNGf»
on error
	return "none"
end try
set f to open for access POSIX file %q with write permission
try
	write d to f
end try
close access f
return "image"`

// clipboardTool runs a clipboard program and returns its output.
func clipboardTool(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), clipboardTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s did not answer in %v", name, clipboardTimeout)
	}
	return out, err
}

// clipboardText reads plain text off the OS clipboard ("" when there is none
// or no tool to read it), so ctrl+v pastes text as well as images.
func clipboardText() string {
	var out []byte
	var err error
	switch runtime.GOOS {
	case "darwin":
		out, err = clipboardTool("pbpaste")
	case "linux":
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			out, err = clipboardTool("wl-paste", "--no-newline")
		} else {
			out, err = clipboardTool("xclip", "-selection", "clipboard", "-o")
		}
	default:
		return ""
	}
	if err != nil {
		return ""
	}
	return normalizePaste(string(out))
}

// normalizePaste makes line endings "\n": a CRLF or lone CR paste would
// otherwise show as blank lines between every line.
func normalizePaste(s string) string {
	s = strings.ReplaceAll(s, "\x00", "") // Windows: the Shift key of a capital in the paste
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// newPastePath makes dir (owner-only) and names a fresh file in it, so a
// second paste never overwrites the first.
func newPastePath(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "image-"+time.Now().Format("20060102-150405.000")+".png"), nil
}

// checkPNG keeps dst only if it really is a PNG (magic bytes), so a failed
// write never leaves a bogus path in the prompt.
func checkPNG(dst string) (string, error) {
	b, err := os.ReadFile(dst)
	if err != nil || !bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		os.Remove(dst)
		return "", fmt.Errorf("clipboard image was not saved as PNG")
	}
	return dst, nil
}

// copyNative puts text on the OS clipboard with the platform tool, off the
// UI loop. Missing tools are ignored: OSC52 may still have worked.
func copyNative(text string) tea.Cmd {
	return func() tea.Msg {
		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.Command("pbcopy")
		case "linux":
			switch {
			case os.Getenv("WAYLAND_DISPLAY") != "":
				cmd = exec.Command("wl-copy")
			default:
				cmd = exec.Command("xclip", "-selection", "clipboard")
			}
		case "windows":
			cmd = exec.Command("clip")
		default:
			return nil
		}
		cmd.Stdin = strings.NewReader(text)
		cmd.Run()
		return nil
	}
}
