package ui

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func pk(name string) tea.KeyPressMsg {
	k, err := ParseKey(name)
	if err != nil {
		panic(err)
	}
	return k
}

func tempImage(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Every way a terminal or multiplexer names a pasted image becomes a token,
// at the start and in the middle of a prompt, and is sent as its quoted path.
func TestPastedImageForms(t *testing.T) {
	plain := tempImage(t, "shot.png")
	odd := tempImage(t, "Bob's shot (1) 50%.png")
	fileURL := (&url.URL{Scheme: "file", Path: odd}).String()
	for _, c := range []struct{ name, paste, path string }{
		{"path", plain, plain},
		{"single quotes", "'" + plain + "'", plain},
		{"double quotes", "\"" + plain + "\"", plain},
		{"at", "@" + plain, plain},
		{"at, trailing space", "@" + plain + " ", plain},
		{"at, quoted", "@\"" + plain + "\"", plain},
		{"file url", "file://" + plain, plain},
		{"file url with host", "file://localhost" + plain, plain},
		{"file url, escaped", fileURL, odd},
		{"at, odd name", "@" + odd, odd},
		{"shell escapes", strings.NewReplacer(" ", "\\ ", "(", "\\(", ")", "\\)", "'", "\\'").Replace(odd), odd},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := newM(t, Config{}, 100, 30)
			m.Update(tea.PasteMsg{Content: c.paste})
			if v := m.ComposerValue(); v != "[Image #1] " {
				t.Fatalf("composer %q", v)
			}

			m, r := newM(t, Config{}, 100, 30)
			typeIn(m, "look at  please")
			for range " please" {
				m.Update(pk("left"))
			}
			m.Update(tea.PasteMsg{Content: c.paste})
			if v := m.ComposerValue(); v != "look at [Image #1]  please" {
				t.Fatalf("mid-prompt composer %q", v)
			}
			m.Update(pk("enter"))
			if s := r.lastSubmit(t).Text; s != "look at \""+c.path+"\"  please" {
				t.Fatalf("sent %q", s)
			}
		})
	}
}

// A relative path is sent as the absolute one: the server only attaches
// images it can find from anywhere.
func TestPastedRelativeImageIsSentAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("rel.png", []byte("x"), 0o600)
	m, r := newM(t, Config{}, 100, 30)
	m.Update(tea.PasteMsg{Content: "@rel.png"})
	m.Update(pk("enter"))
	if s := strings.Trim(r.lastSubmit(t).Text, "\""); !filepath.IsAbs(s) || filepath.Base(s) != "rel.png" {
		t.Fatalf("sent %q", s)
	}
}

// Right after a paste the cursor moves and text goes in before and after the
// token; a paste against a word keeps a space between them.
func TestEditAroundPastedImage(t *testing.T) {
	p := tempImage(t, "shot.png")
	m, _ := newM(t, Config{}, 60, 30)
	typeIn(m, "see")
	m.Update(tea.PasteMsg{Content: "@" + p + " "})
	typeIn(m, "now")
	m.Update(pk("home"))
	typeIn(m, "please ")
	m.Update(pk("end"))
	m.Update(pk("left"))
	typeIn(m, "!")
	if v := m.ComposerValue(); v != "please see [Image #1] no!w" {
		t.Fatalf("composer %q", v)
	}
}

// Up and down move through a prompt that wraps over several rows. They used
// to jump to an older prompt instead, and down emptied the box.
func TestArrowsMoveInsideWrappedPrompt(t *testing.T) {
	m, _ := newM(t, Config{}, 40, 30)
	typeIn(m, "first")
	m.Update(pk("enter"))
	long := strings.Repeat("word ", 20)
	typeIn(m, long)
	m.Update(pk("up"))
	if v := m.ComposerValue(); v != long {
		t.Fatalf("up replaced the prompt with %q", v)
	}
	typeIn(m, "X")
	if v := m.ComposerValue(); v == long+"X" || !strings.Contains(v, "X") {
		t.Fatalf("up did not move the cursor: %q", v)
	}
	draft := m.ComposerValue()
	m.Update(pk("down"))
	m.Update(pk("down"))
	if v := m.ComposerValue(); v != draft {
		t.Fatalf("down changed the prompt to %q", v)
	}
	// From the top row up still recalls history, and down brings the draft back.
	for i := 0; i < 8; i++ {
		m.Update(pk("up"))
	}
	if v := m.ComposerValue(); v != "first" {
		t.Fatalf("history after the top row: %q", v)
	}
	m.Update(pk("down"))
	if v := m.ComposerValue(); v != draft {
		t.Fatalf("the draft was lost: %q", v)
	}
}

// stubClipboard makes ctrl+v read msg, once release is closed.
func stubClipboard(t *testing.T, msg pastedPathMsg) (release func()) {
	t.Helper()
	old, gate := readClipboard, make(chan struct{})
	readClipboard = func() pastedPathMsg { <-gate; return msg }
	t.Cleanup(func() { readClipboard = old })
	return func() { close(gate) }
}

// ctrl+v while the clipboard tool hangs: the UI goes on, the spot is marked,
// and the image lands there with the cursor left where the user has it.
func TestClipboardImageLandsWhereItWasPasted(t *testing.T) {
	p := tempImage(t, "a b.png")
	release := stubClipboard(t, pastedPathMsg{path: p})
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "see")
	_, cmd := m.Update(pk("ctrl+v")) // would hang here if the read ran in the UI loop
	if v := m.ComposerValue(); v != "see[Pasting #1…]" {
		t.Fatalf("no sign of the paste: %q", v)
	}
	typeIn(m, " and tell me")
	m.Update(pk("left"))
	release()
	land(t, m, cmd)
	typeIn(m, "!")
	if v := m.ComposerValue(); v != "see [Image #1]  and tell m!e" {
		t.Fatalf("composer %q", v)
	}
	m.Update(pk("enter"))
	if s := r.lastSubmit(t).Text; s != "see \""+p+"\"  and tell m!e" {
		t.Fatalf("sent %q", s)
	}
}

// land runs cmd until its clipboard read answers and gives that to m.
func land(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	var find func(c tea.Cmd) bool
	find = func(c tea.Cmd) bool {
		if c == nil {
			return false
		}
		switch msg := c().(type) {
		case pastedPathMsg:
			m.Update(msg)
			return true
		case tea.BatchMsg:
			for _, c := range msg {
				if find(c) {
					return true
				}
			}
		}
		return false
	}
	if !find(cmd) {
		t.Fatal("ctrl+v read no clipboard")
	}
}

// Enter before the image is there sends the prompt once it is, with it.
func TestEnterWaitsForPastedImage(t *testing.T) {
	p := tempImage(t, "a.png")
	release := stubClipboard(t, pastedPathMsg{path: p})
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "what is ")
	_, cmd := m.Update(pk("ctrl+v"))
	m.Update(pk("enter"))
	if n := len(r.submits()); n != 0 {
		t.Fatalf("%d prompts sent without the image", n)
	}
	release()
	land(t, m, cmd)
	if s := r.lastSubmit(t).Text; s != "what is \""+p+"\"" || m.ComposerValue() != "" {
		t.Fatalf("sent %q, composer %q", s, m.ComposerValue())
	}
}

// A paste that fails keeps the prompt and says why, also after enter.
func TestFailedClipboardPasteKeepsPrompt(t *testing.T) {
	release := stubClipboard(t, pastedPathMsg{err: errors.New("osascript did not answer in 10s")})
	m, r := newM(t, Config{}, 100, 30)
	typeIn(m, "what is ")
	_, cmd := m.Update(pk("ctrl+v"))
	m.Update(pk("enter"))
	release()
	land(t, m, cmd)
	if len(r.submits()) != 0 || m.ComposerValue() != "what is " || !strings.Contains(trText(m), "did not answer") {
		t.Fatalf("submits %d composer %q transcript:\n%s", len(r.submits()), m.ComposerValue(), trText(m))
	}
}

// Deleting the placeholder drops the paste, and says so.
func TestDeletedPlaceholderDropsPasteAloud(t *testing.T) {
	release := stubClipboard(t, pastedPathMsg{path: tempImage(t, "a.png")})
	m, _ := newM(t, Config{}, 100, 30)
	_, cmd := m.Update(pk("ctrl+v"))
	m.Update(pk("backspace"))
	release()
	land(t, m, cmd)
	if strings.Contains(m.ComposerValue(), "[Image") || !strings.Contains(trText(m), "paste dropped") {
		t.Fatalf("composer %q transcript:\n%s", m.ComposerValue(), trText(m))
	}
}

// The @file menu lists the folder beside the UI: keys work meanwhile, a slow
// listing shows, and one that comes after its word is gone is ignored.
func TestMentionListingNeverBlocksKeys(t *testing.T) {
	old, gate := listFolder, make(chan struct{})
	listFolder = func(string) []string { <-gate; return []string{"main.go"} }
	t.Cleanup(func() { listFolder = old })
	m, _ := newM(t, Config{Dir: t.TempDir()}, 100, 30)
	typeIn(m, "open @ma") // would hang here if the listing ran in the UI loop
	first := m.at.id
	if !m.MentionLoading() || m.CtlMenu().Loading != true {
		t.Fatal("the listing is not under way")
	}
	m.Update(mentionSlowMsg{first})
	if !strings.Contains(trScreen(m), "listing files") {
		t.Fatalf("a slow listing does not show:\n%s", trScreen(m))
	}
	typeIn(m, " x @m")
	m.Update(mentionFilesMsg{first, []string{"stale.go"}})
	if mn := m.CtlMenu(); !mn.Loading {
		t.Fatalf("a listing for an older word was used: %+v", mn)
	}
	close(gate)
	m.Update(mentionFilesMsg{m.at.id, listFolder("")})
	if mn := m.CtlMenu(); len(mn.Items) != 1 || mn.Items[0] != "@main.go" {
		t.Fatalf("menu %+v", mn)
	}
}

func trScreen(m *Model) string { return ansi.Strip(m.ViewString()) }

// ctrl+v starts one osascript, and plain text is pasted as text: AppleScript
// turns it into a "file" when asked for one, so it must be asked first.
func TestClipboardScriptRunsOnce(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("osascript")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := "#!/bin/sh\necho run >> " + log + "\ncase \"$2\" in *'clipboard info for «class furl»'*) echo none;; *) echo /plain text;; esac\n"
	os.WriteFile(filepath.Join(bin, "osascript"), []byte(script), 0o755)
	os.WriteFile(filepath.Join(bin, "pbpaste"), []byte("#!/bin/sh\nprintf 'plain text'\n"), 0o755)
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	t.Setenv("XDG_CACHE_HOME", bin)
	t.Setenv("HOME", bin)
	msg := readClipboard()
	runs, _ := os.ReadFile(log)
	if msg.path != "" || msg.text != "plain text" || msg.err != nil || strings.Count(string(runs), "run") != 1 {
		t.Fatalf("%+v after %q", msg, runs)
	}
}
