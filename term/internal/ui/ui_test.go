package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

func TestParagraphCutSkipsFences(t *testing.T) {
	cases := map[string]int{
		"abc":                          -1,
		"abc\n\ndef":                   5,
		"```\na\n\nb\n":                -1,
		"```\na\n\nb\n```\n\nx":        14,
		"p\n\n```go\nx\n\ny\n```\nz\n": 3,
	}
	for in, want := range cases {
		if got := lastParagraphCut(in); got != want {
			t.Errorf("%q: got %d want %d", in, got, want)
		}
	}
}

func TestStreamingFreezesParagraphsOnce(t *testing.T) {
	tr := newTranscript(60)
	for _, d := range strings.SplitAfter("hello world. second sentence\n\nnext para streaming", " ") {
		tr.appendText(d)
	}
	if len(tr.blocks) != 1 {
		t.Fatalf("want 1 frozen block, got %d", len(tr.blocks))
	}
	if !strings.Contains(tr.pend.String(), "next para") {
		t.Fatalf("tail lost: %q", tr.pend.String())
	}
	first := tr.blocks[0].lines
	tr.appendText(" more")
	if &tr.blocks[0].lines[0] != &first[0] {
		t.Fatal("frozen block re-rendered on a delta")
	}
	if got := len(tr.view(5)); got != 5 {
		t.Fatalf("view height %d", got)
	}
}

func TestToolRowAndPatch(t *testing.T) {
	tr := newTranscript(80)
	tr.toolCall(wire.ToolCall{ID: "1", Name: "edit", Summary: "a.go", Patch: "@@ -1 +1 @@\n-a\n+b\n"})
	tr.toolCall(wire.ToolCall{ID: "2", Name: "bash", Summary: "ls", Patch: "+ignored"})
	if n := len(tr.blocks[0].lines); n != 4 {
		t.Fatalf("edit row lines=%d", n)
	}
	if n := len(tr.blocks[1].lines); n != 1 {
		t.Fatalf("bash must not draw a patch, lines=%d", n)
	}
	tr.toolResult(wire.ToolResult{ID: "2", OK: false, Output: "boom"})
	if !strings.Contains(ansi.Strip(strings.Join(tr.blocks[1].lines, "\n")), "boom") {
		t.Fatal("failure output not shown")
	}
}

func TestScrollHoldsPositionWhileStreaming(t *testing.T) {
	tr := newTranscript(40)
	for i := 0; i < 50; i++ {
		tr.addNote("line")
	}
	tr.scroll(10, 5)
	before := tr.offset
	tr.addNote("new")
	if tr.offset != before+1 {
		t.Fatalf("offset %d -> %d; view would jump", before, tr.offset)
	}
}

func kp(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func TestComposerSubmitCancelHistoryAsk(t *testing.T) {
	var out []wire.Out
	m := New(Config{Model: "m", Folder: "f", Send: func(o wire.Out) { out = append(out, o) }})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	for _, c := range "hi" {
		m.Update(kp(string(c)))
	}
	m.Update(kp("enter"))
	m.Update(kp("esc"))
	if len(out) != 2 {
		t.Fatalf("out=%v", out)
	}
	if s, ok := out[0].(wire.Submit); !ok || s.Text != "hi" {
		t.Fatalf("submit=%#v", out[0])
	}
	if _, ok := out[1].(wire.Cancel); !ok {
		t.Fatalf("want cancel, got %#v", out[1])
	}
	m.Update(kp("up"))
	if m.ComposerValue() != "hi" {
		t.Fatalf("history: %q", m.ComposerValue())
	}
	m.comp.Reset()
	m.Update(InMsg{wire.Ask{ID: "a1", Prompt: "run it?", Options: []string{"yes", "no"}}})
	if !strings.Contains(ansi.Strip(m.ViewString()), "run it?") {
		t.Fatal("ask line not drawn")
	}
	m.Update(kp("y"))
	if a, ok := out[2].(wire.Answer); !ok || a.AskID != "a1" || a.Text != "yes" {
		t.Fatalf("answer=%#v", out[2])
	}
	if v := ansi.Strip(m.ViewString()); m.ask != nil || strings.Contains(v, "enter confirm") || !strings.Contains(v, "allowed once: run it?") {
		t.Fatalf("ask not cleared / not noted:\n%s", v)
	}
}

func TestTodoStripHiddenWhenEmpty(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	h := m.transcriptHeight()
	m.Update(InMsg{wire.Todo{Items: []wire.TodoItem{{Text: "x", Status: "active"}}}})
	if m.transcriptHeight() != h-1 {
		t.Fatal("todo strip should take one line")
	}
	if got := strings.Count(m.ViewString(), "\n") + 1; got != 20 {
		t.Fatalf("screen lines=%d", got)
	}
}

func TestSlashCommands(t *testing.T) {
	var out []wire.Out
	m := New(Config{Model: "m", Folder: "f", Send: func(o wire.Out) { out = append(out, o) }})
	typeIn := func(s string) {
		for _, r := range s {
			m.Update(kp(string(r)))
		}
	}
	typeIn("/wa")
	if !strings.Contains(ansi.Strip(m.ViewString()), "— this session's listeners") {
		t.Fatalf("no suggestion:\n%s", ansi.Strip(m.ViewString()))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.ComposerValue() != "/watches " {
		t.Fatalf("tab = %q", m.ComposerValue())
	}
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "watches" {
		t.Fatalf("sent %#v", out)
	}
	m.Update(InMsg{In: wire.Result{Query: "watches", Output: "core (2): bash, read"}})
	if !strings.Contains(ansi.Strip(m.ViewString()), "core (2): bash, read") {
		t.Fatal("result not shown")
	}
	n := len(out)
	typeIn("/bogus")
	m.Update(kp("enter"))
	if len(out) != n || !strings.Contains(ansi.Strip(m.ViewString()), "unknown command /bogus") {
		t.Fatal("unknown command not reported locally")
	}
	typeIn("/clear")
	m.Update(kp("enter"))
	if _, ok := out[len(out)-1].(wire.NewSession); !ok || strings.Contains(ansi.Strip(m.ViewString()), "bash, read") {
		t.Fatal("/clear did not reset")
	}
	typeIn("//etc is a path")
	m.Update(kp("enter"))
	// Sent as typed: the server strips the escape (and never expands it).
	if s, ok := out[len(out)-1].(wire.Submit); !ok || s.Text != "//etc is a path" || !strings.Contains(ansi.Strip(m.ViewString()), "/etc is a path") {
		t.Fatalf("escape = %#v", out[len(out)-1])
	}
	typeIn("/resume abc")
	m.Update(kp("enter"))
	if r, ok := out[len(out)-1].(wire.Resume); !ok || r.ID != "abc" {
		t.Fatalf("resume = %#v", out[len(out)-1])
	}
	typeIn("/model one/m2")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "model" || q.Arg != "one/m2" {
		t.Fatalf("model = %#v", out[len(out)-1])
	}
	m.Update(InMsg{In: wire.Result{Query: "model", Output: "one/m1 → one/m2; prompt cache starts cold"}})
	if il := ansi.Strip(m.infoLine()); !strings.Contains(il, "m2 one") {
		t.Fatalf("info line: %q", il)
	}
	// /model with a bare name stays in the current provider (now "one").
	typeIn("/model m3")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "model" || q.Arg != "one/m3" {
		t.Fatalf("bare model = %#v", out[len(out)-1])
	}
	// /model alone lists this provider's models only.
	typeIn("/model")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "models" || q.Arg != "one" || m.pick == nil || m.pick.title != "Models · one" {
		t.Fatalf("model picker = %#v", out[len(out)-1])
	}
	m.Update(kp("esc"))
	// /models <search> opens every provider's models with the search typed in.
	typeIn("/models sonnet")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "models" || q.Arg != "" || m.pick == nil || m.pick.filter != "sonnet" {
		t.Fatalf("models search = %#v", out[len(out)-1])
	}
	m.Update(kp("esc"))
	// /provider <id> switches to that provider's default; /providers still works.
	typeIn("/provider two")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "model" || q.Arg != "two" {
		t.Fatalf("provider = %#v", out[len(out)-1])
	}
	typeIn("/providers")
	m.Update(kp("enter"))
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "providers" || m.pick == nil {
		t.Fatalf("providers alias = %#v", out[len(out)-1])
	}
	m.Update(kp("esc"))
	typeIn("/connect openai")
	if _, cmd := m.Update(kp("enter")); cmd == nil {
		t.Fatal("/connect ran nothing")
	}
	m.Update(connectDone{})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "reload" {
		t.Fatalf("after connect = %#v", out[len(out)-1])
	}
	typeIn("/quit")
	if _, cmd := m.Update(kp("enter")); cmd == nil {
		t.Fatal("/quit did not quit")
	}
}

func TestStateReportedForHerdr(t *testing.T) {
	var got []string
	m := New(Config{Send: func(wire.Out) {}, OnState: func(st, sess, msg string) { got = append(got, st+"|"+sess+"|"+msg) }})
	for _, r := range "hi" {
		m.Update(kp(string(r)))
	}
	m.Update(kp("enter"))
	m.Update(InMsg{In: wire.Text{Header: wire.Header{Session: "s1"}, Delta: "x"}})
	m.Update(InMsg{In: wire.Ask{Header: wire.Header{Session: "s1"}, ID: "a", Prompt: "run?", Options: []string{"yes", "no"}}})
	m.Update(kp("y"))
	m.Update(InMsg{In: wire.Done{Header: wire.Header{Session: "s1"}}})
	s := strings.Join(got, "\n")
	for _, want := range []string{"working||", "working|s1|", "blocked|s1|run?", "idle|s1|"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in\n%s", want, s)
		}
	}
}

func TestImageRendersAsHalfBlocks(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for x := 0; x < 40; x++ {
		for y := 0; y < 20; y++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	p := filepath.Join(dir, "cat.png")
	f, _ := os.Create(p)
	png.Encode(f, img)
	f.Close()
	got := withImages(nil, "The image is saved at "+p+".", 80)
	if len(got) < 2 || !strings.Contains(got[0], "▀") || !strings.Contains(got[0], "38;2;255;0;0") {
		t.Fatalf("no image lines: %q", got)
	}
	if n := len(withImages(nil, "missing "+filepath.Join(dir, "nope.png"), 80)); n != 0 {
		t.Fatalf("rendered a missing file: %d lines", n)
	}
}

func TestMarkdownImagesInPlaceAndRemote(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, color.RGBA{0, 0, 255, 255})
		}
	}
	p := filepath.Join(dir, "blue.png")
	f, _ := os.Create(p)
	png.Encode(f, img)
	f.Close()
	var buf bytes.Buffer
	png.Encode(&buf, img)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(buf.Bytes()) }))
	defer srv.Close()

	tr := newTranscript(80)
	tr.appendText("BEFORE\n\n![a blue box](" + p + ")\n\nAFTER\n\n![remote](" + srv.URL + "/x.png)\n\n")
	all := func() string {
		var s []string
		for _, b := range tr.blocks {
			s = append(s, b.lines...)
		}
		return strings.Join(s, "\n")
	}
	got := all()
	b, i, a := strings.Index(got, "BEFORE"), strings.Index(got, "▀"), strings.Index(got, "AFTER")
	if b < 0 || i < 0 || a < 0 || !(b < i && i < a) {
		t.Fatalf("image not drawn in place: before=%d img=%d after=%d", b, i, a)
	}
	select {
	case <-ImageReady:
	case <-time.After(5 * time.Second):
		t.Fatal("remote image never arrived")
	}
	tr.rerenderImages()
	if n := strings.Count(all(), "    a blue box") + strings.Count(all(), "    remote"); n != 2 {
		t.Fatalf("want both images captioned, got %d:\n%s", n, all())
	}
}

func TestPaletteAndModelPicker(t *testing.T) {
	var out []wire.Out
	m := New(Config{Model: "a/x", Send: func(o wire.Out) { out = append(out, o) }})
	m.Update(tea.WindowSizeMsg{Width: 90, Height: 40})
	m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if m.pick == nil || !strings.Contains(ansi.Strip(m.ViewString()), "Commands") {
		t.Fatal("ctrl+p did not open the palette")
	}
	for _, r := range "switch model" {
		m.Update(kp(string(r)))
	}
	if m.ComposerValue() != "" {
		t.Fatal("palette keys leaked into the composer")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.pick == nil || m.pick.title != "Models" {
		t.Fatal("model picker not opened from palette")
	}
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "models" {
		t.Fatalf("no models query: %#v", out)
	}
	m.Update(InMsg{wire.Result{Query: "models", Output: "current a/x  (/model ...)\n\nAlpha  (a, 2 models)\n▶ a/x  200k  (default)\n  a/y\n\nBeta  (b, 1 models)\n  b/z"}})
	if len(m.pick.items) != 4 || m.pick.items[0].value != reloadModels || m.pick.items[1].group != "Alpha" || !m.pick.items[1].current || m.pick.items[3].value != "b/z" {
		t.Fatalf("items %+v", m.pick.items)
	}
	for _, r := range "reload" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "models" || q.Arg != "refresh" || m.pick == nil || !m.pick.loading {
		t.Fatalf("reload did not re-ask with refresh: %#v", out[len(out)-1])
	}
	m.Update(InMsg{wire.Result{Query: "models", Output: "current a/x  (/model ...)\n\nAlpha  (a, 2 models)\n▶ a/x  200k  (default)\n  a/y\n\nBeta  (b, 1 models)\n  b/z"}})
	m.Update(kp("z"))
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "model" || q.Arg != "b/z" || m.pick != nil {
		t.Fatalf("pick did not switch: %#v", out[len(out)-1])
	}
}

func TestEscShowsCancellingOnce(t *testing.T) {
	n := 0
	m := New(Config{Send: func(o wire.Out) {
		if _, ok := o.(wire.Cancel); ok {
			n++
		}
	}})
	m.Update(InBatch{wire.Text{Delta: "a"}, wire.Text{Delta: "b"}})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if n != 1 || !strings.Contains(ansi.Strip(m.ViewString()), "Cancelling") {
		t.Fatalf("cancels=%d", n)
	}
	m.Update(InMsg{wire.Done{}})
	if m.cancelling || m.busy {
		t.Fatal("done did not clear")
	}
}

func TestContextPanel(t *testing.T) {
	var out []wire.Out
	m := New(Config{Model: "a/x", Send: func(o wire.Out) { out = append(out, o) }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	for _, r := range "/context" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "inventory" || m.pick == nil {
		t.Fatalf("no inventory query: %#v", out)
	}
	inv := `{"model":"a/x","window":200000,"used":50000,"compacts":160000,
	 "parts":[{"name":"system prompt","tokens":3000},{"name":"tools","tokens":9000},{"name":"messages","tokens":38000}],
	 "tools":[{"Name":"bash","Source":"builtin","Tier":"core","Desc":"run a shell command","Tokens":400}],
	 "skills":[{"Name":"pdf","Desc":"work with PDFs"}],"mcp":[{"Name":"gh","Status":"connected","Tools":12}]}`
	m.Update(InMsg{wire.Result{Query: "inventory", Output: inv}})
	v := ansi.Strip(m.ViewString())
	for _, want := range []string{"50.0k / 200.0k tokens · 25%", "messages ~38.0k", "compacts at 160.0k", "Skills", "MCP"} {
		if !strings.Contains(v, want) {
			t.Fatalf("missing %q:\n%s", want, v)
		}
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab}) // Skills
	if !strings.Contains(ansi.Strip(m.ViewString()), "work with PDFs") {
		t.Fatal("skills tab empty")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.pick != nil || !strings.HasPrefix(m.ComposerValue(), "use the pdf skill") {
		t.Fatalf("skill pick: %q", m.ComposerValue())
	}
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
}

func TestSubAgentRowAndView(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(InBatch{
		wire.ToolCall{ID: "t1", Name: "task", Args: map[string]any{"agent": "explore", "description": "find the config loader", "prompt": "Find where config is loaded"}},
		wire.ToolCall{ID: "c1", Name: "grep", Summary: "LoadConfig", Parent: "t1"},
		wire.ToolResult{ID: "c1", OK: true, Output: "core/x.go:12", Parent: "t1"},
	})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "explore  find the config loader") || !strings.Contains(v, "1 tool · grep LoadConfig") || strings.Count(v, "LoadConfig") != 1 {
		t.Fatalf("row:\n%s", v)
	}
	m.Update(InMsg{wire.ToolResult{ID: "t1", OK: true, Output: "Config is loaded in **core/x.go:12**."}})
	y := -1
	for i, b := range m.tr.viewBlock {
		if b >= 0 && m.tr.blocks[b].sub != nil {
			y = i
			break
		}
	}
	m.Update(tea.MouseClickMsg{X: 5, Y: y, Button: tea.MouseLeft})
	m.Update(tea.MouseReleaseMsg{X: 5, Y: y, Button: tea.MouseLeft})
	v = ansi.Strip(m.ViewString())
	if m.focus == nil || !strings.Contains(v, "Find where config is loaded") || !strings.Contains(v, "Config is loaded in") || !strings.Contains(v, "esc back") {
		t.Fatalf("detail:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.focus != nil {
		t.Fatal("esc did not go back")
	}
	m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if m.pick == nil || !strings.Contains(ansi.Strip(m.ViewString()), "explore · find the config loader") {
		t.Fatal("ctrl+a list")
	}
}

func TestSlashDropdownAndCopy(t *testing.T) {
	var out []wire.Out
	m := New(Config{Send: func(o wire.Out) { out = append(out, o) }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m.Update(kp("/"))
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "/agents") || !strings.Contains(v, "— Karya servers on this machine") || !strings.Contains(v, "↑↓ choose") {
		t.Fatalf("dropdown:\n%s", v)
	}
	m.Update(kp("s"))
	m.Update(kp("e"))
	m.Update(kp("s")) // /ses -> sessions only
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if q, ok := out[len(out)-1].(wire.Query); !ok || q.Name != "sessions" {
		t.Fatalf("enter on dropdown: %#v", out)
	}
	m.Update(InMsg{wire.Result{Query: "sessions", Output: "s1 first session"}})
	m.ViewString()
	y := -1
	for i, l := range m.screen {
		if strings.Contains(ansi.Strip(l), "s1 first session") {
			y = i
		}
	}
	m.Update(tea.MouseClickMsg{Y: y - 2, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{Y: y, Button: tea.MouseLeft})
	if !strings.Contains(m.ViewString(), "\x1b[") {
		t.Fatal("no highlight")
	}
	_, cmd := m.Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
	if cmd == nil || !strings.Contains(ansi.Strip(m.statusLine()), "copied") {
		t.Fatal("no copy")
	}
}

func TestAgentStrip(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(InMsg{wire.ToolCall{ID: "t1", Name: "task", Args: map[string]any{"description": "run the checks"}}})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "⏺ main") || !strings.Contains(v, "◯ general  run the checks") || !strings.Contains(v, "← → 1 agent") {
		t.Fatalf("strip:\n%s", v)
	}
	if got := strings.Count(m.ViewString(), "\n") + 1; got != 30 {
		t.Fatalf("screen lines=%d", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.focus == nil || !strings.Contains(ansi.Strip(m.ViewString()), "⏺ general") {
		t.Fatal("right did not switch")
	}
	m.ViewString()
	m.Update(tea.MouseClickMsg{Y: m.stripTop + 1, Button: tea.MouseLeft})
	if m.focus != nil {
		t.Fatal("click on main did not switch back")
	}
}

func TestThinkingStreamsInOneBlock(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(InBatch{wire.Thought{Delta: "Let me look "}, wire.Thought{Delta: "at the files."}, wire.Text{Delta: "Done.\n\n"}})
	v := ansi.Strip(m.ViewString())
	if strings.Count(v, "✻ thinking") != 1 || !strings.Contains(v, "Let me look at the files.") || !strings.Contains(v, "Done.") {
		t.Fatalf("thinking:\n%s", v)
	}
}

func TestSubAgentTextAndTokens(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(InBatch{
		wire.ToolCall{ID: "t1", Name: "task", Args: map[string]any{"description": "audit"}},
		wire.ChildText{Parent: "t1", Text: "Looking at the server first."},
		wire.ChildUsage{Parent: "t1", Input: 2000, Output: 100},
	})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "↓2.1k tokens") {
		t.Fatalf("tokens:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "Looking at the server first.") {
		t.Fatalf("child text not in its view:\n%s", v)
	}
}

func TestUsagePanelAndHeader(t *testing.T) {
	m := New(Config{Model: "a/x", Folder: "proj"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "Karya") || !strings.Contains(strings.Split(v, "\n")[1], "Karya") {
		t.Fatalf("header not at the top:\n%s", v)
	}
	for _, r := range "hi" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(InBatch{wire.ToolCall{ID: "1", Name: "read"}, wire.ToolResult{ID: "1", OK: true, Elapsed: 40}, wire.Usage{Input: 1200, Output: 300}, wire.Done{}})
	for _, r := range "/usage" {
		m.Update(kp(string(r)))
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "1 turns") || !strings.Contains(v, "1.2k in · 300 out") || !strings.Contains(v, "1 runs") {
		t.Fatalf("usage:\n%s", v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if !strings.Contains(ansi.Strip(m.ViewString()), "read") {
		t.Fatal("tools tab")
	}
}

func TestThemePreviewAndCancel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	if cur.Name != "karya" {
		t.Fatalf("default theme %q", cur.Name)
	}
	m.openThemes()
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if cur.Name != "claude" {
		t.Fatalf("preview %q", cur.Name)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cur.Name != "karya" {
		t.Fatal("esc did not restore")
	}
	m.openThemes()
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cur.Name != "opencode" {
		t.Fatalf("pick %q", cur.Name)
	}
	applyTheme(themes[0])
	LoadTheme()
	if cur.Name != "opencode" {
		t.Fatal("not saved")
	}
	applyTheme(themes[0])
}

func TestIdleAgentsCollapse(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	for _, id := range []string{"a", "b", "c"} {
		m.Update(InBatch{wire.ToolCall{ID: id, Name: "task", Args: map[string]any{"description": "job " + id}}, wire.ToolResult{ID: id, OK: true, Output: "ok"}})
	}
	m.Update(InMsg{wire.ToolCall{ID: "d", Name: "task", Args: map[string]any{"description": "still going"}}})
	v := ansi.Strip(m.ViewString())
	if !strings.Contains(v, "3 idle agents") || !strings.Contains(v, "still going") || strings.Contains(v, "◯ general  job a") {
		t.Fatalf("collapse:\n%s", v)
	}
}

func TestToolArgsArriveLater(t *testing.T) {
	m := New(Config{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m.Update(InMsg{wire.ToolCall{ID: "w1", Name: "Write"}})
	m.Update(InMsg{wire.ToolCall{ID: "w1", Name: "Write", Summary: "/tmp/a.txt"}})
	m.Update(InMsg{wire.Notice{Text: "retrying 1/2 in 500ms (HTTP 529)"}})
	v := ansi.Strip(m.ViewString())
	if strings.Count(v, "Write") != 1 || !strings.Contains(v, "/tmp/a.txt") || !strings.Contains(v, "retrying 1/2") {
		t.Fatalf("args update / notice:\n%s", v)
	}
	m.Update(InMsg{wire.ToolResult{ID: "w1", OK: true}})
	if m.toolUse["Write"] != 1 || m.toolRuns != 1 {
		t.Fatalf("counted twice: %d/%d", m.toolUse["Write"], m.toolRuns)
	}
}

func TestPastedPathGoesIntoComposer(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.comp.SetValue("look at")
	m.Update(pastedPathMsg{path: "/tmp/a b.png"})
	if got := m.ComposerValue(); got != `look at [Image #1] ` {
		t.Fatalf("composer %q", got)
	}
	m.Update(pastedPathMsg{})
	if got := m.ComposerValue(); got != `look at [Image #1] ` {
		t.Fatalf("empty paste changed composer: %q", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var sub *wire.Submit
	for _, o := range sent {
		if s, ok := o.(wire.Submit); ok {
			sub = &s
		}
	}
	if sub == nil || sub.Text != `look at "/tmp/a b.png"` {
		t.Fatalf("sent %+v", sub)
	}
}

// A long paste shows as one line in the input and is sent whole.
func TestLongPasteCollapsesAndSendsWhole(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	body := strings.TrimSuffix(strings.Repeat("line\n", 15), "\n")
	m.Update(tea.PasteMsg{Content: body})
	m.comp.InsertString(" fix this")
	if got := m.ComposerValue(); got != "[Pasted text #1 +15 lines] fix this" {
		t.Fatalf("composer %q", got)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	s, ok := sent[len(sent)-1].(wire.Submit)
	if !ok || s.Text != body+" fix this" {
		t.Fatalf("sent %#v", sent[len(sent)-1])
	}
}

// A dragged-in image file becomes an image token.
func TestDroppedImageBecomesToken(t *testing.T) {
	p := filepath.Join(t.TempDir(), "my shot.png")
	os.WriteFile(p, []byte("x"), 0o600)
	m := New(Config{Send: func(wire.Out) {}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(tea.PasteMsg{Content: strings.ReplaceAll(p, " ", `\ `)})
	if got := m.ComposerValue(); got != "[Image #1] " {
		t.Fatalf("composer %q", got)
	}
}

func TestPasteKeepsLines(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(tea.PasteMsg{Content: "one\r\ntwo"})
	if got := m.ComposerValue(); got != "one\ntwo" {
		t.Fatalf("composer %q", got)
	}
	m.Update(pastedPathMsg{text: "\nthree\nfour"}) // ctrl+v with text on the clipboard
	if got := m.ComposerValue(); got != "one\ntwo\nthree\nfour" {
		t.Fatalf("composer %q", got)
	}
}

// A tall paste, the slash list or a permission question must never push the
// input off the bottom of a short window.
func TestInputStaysOnScreen(t *testing.T) {
	ask := wire.Ask{ID: "1", Prompt: "Allow bash ls?", Options: []string{"Allow once", "Always", "Deny"}}
	tall := tea.PasteMsg{Content: strings.Repeat("l\n", 20)}
	cases := map[string][]tea.Msg{
		"plain":     nil,
		"tall":      {tall},
		"slash":     {tea.PasteMsg{Content: "/"}},
		"ask":       {InMsg{ask}},
		"tall+ask":  {tall, InMsg{ask}},
		"tall+busy": {tall, InMsg{wire.Text{Delta: "hi"}}},
	}
	for name, msgs := range cases {
		for _, h := range []int{10, 14, 18, 24, 40} {
			m := New(Config{Send: func(wire.Out) {}})
			m.Update(tea.WindowSizeMsg{Width: 100, Height: h})
			for _, msg := range msgs {
				m.Update(msg)
			}
			v := ansi.Strip(m.ViewString())
			if n := strings.Count(v, "\n") + 1; n > h {
				t.Errorf("%s h=%d: view is %d lines", name, h, n)
			}
			if name != "ask" && name != "tall+ask" && !strings.Contains(v, "› ") {
				t.Errorf("%s h=%d: no input row on screen", name, h)
			}
		}
	}
}

func TestFailedTurnShowsWhy(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(InMsg{wire.Done{Reason: "error: openrouter: HTTP 429: rate limited"}})
	m.Update(InMsg{wire.Done{Reason: "ok"}})
	n := 0
	for _, b := range m.tr.blocks {
		if b.kind == "err" {
			n++
			if !strings.Contains(b.src, "HTTP 429") {
				t.Fatalf("err block %q", b.src)
			}
		}
	}
	if n != 1 {
		t.Fatalf("want 1 error line, got %d", n)
	}
}

func TestHistoryWalksPastSlashCommands(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.hist = []string{"first prompt", "/models", "/usage", "last prompt"}
	m.histAt = len(m.hist)
	up := tea.KeyPressMsg{Code: tea.KeyUp}
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	for _, want := range []string{"last prompt", "/usage", "/models", "first prompt"} {
		m.Update(up)
		if got := m.ComposerValue(); got != want {
			t.Fatalf("up: got %q, want %q", got, want)
		}
	}
	for _, want := range []string{"/models", "/usage", "last prompt", ""} {
		m.Update(down)
		if got := m.ComposerValue(); got != want {
			t.Fatalf("down: got %q, want %q", got, want)
		}
	}
}

func TestProviderItems(t *testing.T) {
	out := "default claude/default  (config: x)\n✓ claude       acp: /bin/claude\n✗ openai       https://api.openai.com/v1  key env:OPENAI_API_KEY  $OPENAI_API_KEY not set (/connect openai)"
	it := providerItems(out)
	if len(it) != 3 || it[0].value != addProvider {
		t.Fatalf("items: %+v", it)
	}
	if !it[1].current || it[1].value != "claude" || it[2].current || it[2].value != "openai" {
		t.Fatalf("ready flags wrong: %+v", it)
	}
}

func TestSelectionIsColumnPrecise(t *testing.T) {
	m := &Model{screen: []string{"    hello world", "    second line"}}
	m.selFrom, m.selFromX, m.selTo, m.selToX = 0, 10, 1, 8
	if got := m.selection(); got != "world\n  secon" {
		t.Fatalf("got %q", got)
	}
	m.selFrom, m.selFromX, m.selTo, m.selToX = 0, 10, 0, 6 // dragged backwards on one row
	if got := m.selection(); got != "llo w" {
		t.Fatalf("got %q", got)
	}
}
