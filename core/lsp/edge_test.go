package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"
)

// --- framing --------------------------------------------------------------

func frame(body string) string { return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body) }

func TestReadMessageFraming(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    []string // bodies, in order
		wantErr bool     // after the bodies
	}{
		{"three in one buffer", frame(`{"a":1}`) + frame(`{"b":2}`) + frame(`{}`), []string{`{"a":1}`, `{"b":2}`, `{}`}, true},
		{"lowercase header and spaces", "content-length:   3  \r\n\r\nabc", []string{"abc"}, true},
		{"LF only", "Content-Length: 2\n\nhi", []string{"hi"}, true},
		{"stray blank lines", "\r\n\r\n" + frame("x") + "\r\n" + frame("y"), []string{"x", "y"}, true},
		{"zero length", frame(""), []string{""}, true},
		{"unknown headers ignored", "X-Foo: bar\r\nNoColonHere\r\nContent-Length: 1\r\n\r\nz", []string{"z"}, true},
		{"negative length", "Content-Length: -1\r\n\r\n", nil, true},
		{"overflowing length", "Content-Length: 99999999999999999999999\r\n\r\n", nil, true},
		{"max int64", fmt.Sprintf("Content-Length: %d\r\n\r\n", math.MaxInt64), nil, true},
		{"over the cap", fmt.Sprintf("Content-Length: %d\r\n\r\n", MaxMessage+1), nil, true},
		{"truncated body", "Content-Length: 10\r\n\r\nshort", nil, true},
		{"header never ends", "Content-Length: 3\r\n", nil, true},
		{"body with newlines and CRLF", frame("a\r\nb\nc"), []string{"a\r\nb\nc"}, true},
		{"multibyte body", frame("héllo 🌍"), []string{"héllo 🌍"}, true},
	}
	for _, c := range cases {
		for _, oneByte := range []bool{false, true} {
			var r io.Reader = strings.NewReader(c.in)
			if oneByte {
				r = iotest.OneByteReader(r)
			}
			br := bufio.NewReader(r)
			var got []string
			var err error
			func() {
				defer func() {
					if p := recover(); p != nil {
						err = fmt.Errorf("panic: %v", p)
						t.Errorf("%s: ReadMessage panicked: %v", c.name, p)
					}
				}()
				for {
					var b []byte
					b, err = ReadMessage(br)
					if err != nil {
						return
					}
					got = append(got, string(b))
				}
			}()
			if strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Errorf("%s (oneByte=%v): got %q, want %q", c.name, oneByte, got, c.want)
			}
			if (err != nil) != c.wantErr {
				t.Errorf("%s: err=%v", c.name, err)
			}
		}
	}
}

func TestWriteMessageRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	bodies := []string{`{"x":"é"}`, "", strings.Repeat("z", 100_000)}
	for _, b := range bodies {
		if err := WriteMessage(&buf, []byte(b)); err != nil {
			t.Fatal(err)
		}
	}
	br := bufio.NewReader(&buf)
	for _, want := range bodies {
		got, err := ReadMessage(br)
		if err != nil || string(got) != want {
			t.Fatalf("got %d bytes err=%v, want %d", len(got), err, len(want))
		}
	}
}

// pipeConn is a Conn whose other end the test drives by hand.
type pipeConn struct {
	c    *Conn
	in   *bufio.Reader // what the client wrote
	out  io.WriteCloser
	done func()
}

func newPipeConn(t *testing.T, h Handlers) *pipeConn {
	t.Helper()
	cr, sw := io.Pipe() // server -> client
	sr, cw := io.Pipe() // client -> server
	c := NewConn(cr, cw, h)
	p := &pipeConn{c: c, in: bufio.NewReader(sr), out: sw}
	p.done = func() { sw.Close(); sr.Close() }
	t.Cleanup(p.done)
	return p
}

func (p *pipeConn) read(t *testing.T) map[string]any {
	t.Helper()
	b, err := ReadMessage(p.in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (p *pipeConn) send(t *testing.T, s string) {
	t.Helper()
	if _, err := io.WriteString(p.out, frame(s)); err != nil {
		t.Fatal(err)
	}
}

func TestConnSurvivesBadFramesAndStrayResponses(t *testing.T) {
	var mu sync.Mutex
	var notes []string
	p := newPipeConn(t, Handlers{OnNotify: func(m string, _ json.RawMessage) {
		mu.Lock()
		notes = append(notes, m)
		mu.Unlock()
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res := make(chan error, 1)
	var out struct{ V int }
	go func() { res <- p.c.Call(ctx, "m", map[string]any{}, &out) }()
	req := p.read(t)
	id, _ := json.Marshal(req["id"])
	p.send(t, `{not json`)
	p.send(t, `{"jsonrpc":"2.0","id":999,"result":{"V":7}}`) // nobody waits for 999
	p.send(t, `{"jsonrpc":"2.0","method":"window/logMessage","params":{}}`)
	p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"V":42}}`, id))
	if err := <-res; err != nil || out.V != 42 {
		t.Fatalf("call: %v %+v", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notes) != 1 || notes[0] != "window/logMessage" {
		t.Fatalf("notifications: %v", notes)
	}
}

func TestConnOutOfOrderResponses(t *testing.T) {
	p := newPipeConn(t, Handlers{})
	ctx := context.Background()
	type r struct {
		n   int
		err error
	}
	results := make(chan r, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var v int
			err := p.c.Call(ctx, "m", nil, &v)
			results <- r{v, err}
		}()
	}
	a, b := p.read(t), p.read(t)
	if _, has := a["params"]; has {
		t.Errorf("nil params must be omitted: %v", a)
	}
	// Answer in reverse order, each with its id as the result.
	for _, m := range []map[string]any{b, a} {
		id, _ := json.Marshal(m["id"])
		p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, id))
	}
	got := map[int]bool{}
	for i := 0; i < 2; i++ {
		x := <-results
		if x.err != nil {
			t.Fatal(x.err)
		}
		got[x.n] = true
	}
	if len(got) != 2 {
		t.Fatalf("results mixed up: %v", got)
	}
}

func TestConnRPCErrorAndNullResult(t *testing.T) {
	p := newPipeConn(t, Handlers{})
	ctx := context.Background()
	errc := make(chan error, 1)
	go func() { errc <- p.c.Call(ctx, "m", nil, nil) }()
	id, _ := json.Marshal(p.read(t)["id"])
	p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32801,"message":"content modified"}}`, id))
	var re *RPCError
	if err := <-errc; !errors.As(err, &re) || re.Code != CodeContentModified || !strings.Contains(err.Error(), "-32801") {
		t.Fatalf("got %v", err)
	}
	var out []int
	go func() { errc <- p.c.Call(ctx, "m", nil, &out) }()
	id, _ = json.Marshal(p.read(t)["id"])
	p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":null}`, id))
	if err := <-errc; err != nil || out != nil {
		t.Fatalf("null result: %v %v", err, out)
	}
}

func TestConnCancelSendsCancelRequest(t *testing.T) {
	p := newPipeConn(t, Handlers{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- p.c.Call(ctx, "slow", nil, nil) }()
	req := p.read(t)
	cancel()
	c := p.read(t) // the pipe is unbuffered: read the cancel before Call can return
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	params, _ := c["params"].(map[string]any)
	if c["method"] != "$/cancelRequest" || params["id"] != req["id"] {
		t.Fatalf("cancel: %v (request %v)", c, req["id"])
	}
	// A late answer for the cancelled id is dropped quietly.
	id, _ := json.Marshal(req["id"])
	p.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":1}`, id))
}

func TestConnAnswersServerRequests(t *testing.T) {
	p := newPipeConn(t, Handlers{}) // no OnRequest: MethodNotFound
	p.send(t, `{"jsonrpc":"2.0","id":"abc","method":"custom/thing","params":{}}`)
	m := p.read(t)
	e, _ := m["error"].(map[string]any)
	if m["id"] != "abc" || e["code"] != float64(CodeMethodNotFound) {
		t.Fatalf("got %v", m)
	}
	p2 := newPipeConn(t, Handlers{OnRequest: func(method string, _ json.RawMessage) (any, *RPCError) { return nil, nil }})
	p2.send(t, `{"jsonrpc":"2.0","id":5,"method":"client/registerCapability","params":{}}`)
	m = p2.read(t)
	if _, ok := m["result"]; !ok || m["id"] != float64(5) {
		t.Fatalf("nil result must be sent as null: %v", m)
	}
}

func TestConnClosedStream(t *testing.T) {
	p := newPipeConn(t, Handlers{})
	errc := make(chan error, 1)
	go func() { errc <- p.c.Call(context.Background(), "m", nil, nil) }()
	p.read(t)
	p.out.Close() // server stdout ends
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Fatalf("pending call: %v", err)
	}
	<-p.c.Done()
	if !errors.Is(p.c.Err(), ErrClosed) {
		t.Fatalf("Err = %v", p.c.Err())
	}
	if err := p.c.Notify("x", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("notify after close: %v", err)
	}
	if err := p.c.Call(context.Background(), "x", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: %v", err)
	}
}

func TestConnBadFrameEndsStream(t *testing.T) {
	p := newPipeConn(t, Handlers{})
	io.WriteString(p.out, fmt.Sprintf("Content-Length: %d\r\n\r\n", math.MaxInt64))
	select {
	case <-p.c.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("a bad Content-Length did not end the connection")
	}
	if p.c.Err() == nil || errors.Is(p.c.Err(), ErrClosed) {
		t.Fatalf("Err = %v, want the framing error", p.c.Err())
	}
}

// --- positions and URIs ---------------------------------------------------

func TestColumnConversions(t *testing.T) {
	line := "a😀b€c" // 😀 is 2 UTF-16 units, € is 1
	for _, c := range []struct{ rune, utf16 int }{
		{0, 0}, {1, 1}, {2, 3}, {3, 4}, {4, 5}, {5, 6}, {7, 8},
	} {
		if got := runeColToUTF16(line, c.rune); got != c.utf16 {
			t.Errorf("runeColToUTF16(%d) = %d, want %d", c.rune, got, c.utf16)
		}
		if got := utf16ToRuneCol(line, c.utf16); got != c.rune {
			t.Errorf("utf16ToRuneCol(%d) = %d, want %d", c.utf16, got, c.rune)
		}
	}
	// Inside a surrogate pair: counts the whole rune.
	if got := utf16ToRuneCol(line, 2); got != 2 {
		t.Errorf("mid-pair = %d", got)
	}
	if utf16ToRuneCol("", 0) != 0 || runeColToUTF16("", 0) != 0 || utf16ToRuneCol("", 3) != 3 {
		t.Error("empty line")
	}
	if got := utf16ToRuneCol("ab", -1); got != 0 {
		t.Errorf("negative utf16 = %d", got)
	}
}

func TestLineOf(t *testing.T) {
	text := "zero\r\none\n\nthree"
	for i, want := range []string{"zero", "one", "", "three", "", ""} {
		if got := lineOf(text, i); got != want {
			t.Errorf("lineOf(%d) = %q, want %q", i, got, want)
		}
	}
	if lineOf("", 0) != "" {
		t.Error("empty text")
	}
}

func TestURIEdgeCases(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a#b.go", "c?d.go", "e%f.go", "ü ñ.go", "[x].go"} {
		p := filepath.Join(dir, name)
		u := PathToURI(p)
		if !strings.HasPrefix(u, "file://") || strings.ContainsAny(u[len("file://"):], "#? ") {
			t.Errorf("PathToURI(%q) = %q: unescaped", p, u)
		}
		if got := URIToPath(u); got != p {
			t.Errorf("round trip %q -> %q -> %q", p, u, got)
		}
	}
	for _, u := range []string{"", "http://x/y", "untitled:1", "%zz", "file"} {
		if got := URIToPath(u); got != "" {
			t.Errorf("URIToPath(%q) = %q", u, got)
		}
	}
}

func TestCanonical(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	os.MkdirAll(real, 0o755)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	want, _ := filepath.EvalSymlinks(real)
	if got := Canonical(filepath.Join(link, "new.go")); got != filepath.Join(want, "new.go") {
		t.Errorf("not-yet-existing file under a symlink: %q", got)
	}
	if got := Canonical(link); got != want {
		t.Errorf("Canonical(link) = %q", got)
	}
	deep := filepath.Join(dir, "no", "such", "dir", "f.go")
	if got := Canonical(deep); !filepath.IsAbs(got) || filepath.Base(got) != "f.go" {
		t.Errorf("missing parents: %q", got)
	}
}

// --- result parsing -------------------------------------------------------

func TestHoverText(t *testing.T) {
	for in, want := range map[string]string{
		``:                                     "",
		`null`:                                 "",
		`"plain"`:                              "plain",
		`{"kind":"markdown","value":"**md**"}`: "**md**",
		`{"language":"go","value":"func F()"}`: "```go\nfunc F()\n```",
		`["a",{"language":"go","value":"x"},"",null]`: "a\n\n```go\nx\n```",
		`[]`: "",
		`42`: "",
	} {
		if got := hoverText(json.RawMessage(in)); got != want {
			t.Errorf("hoverText(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestParseLocations(t *testing.T) {
	dir := t.TempDir()
	a := PathToURI(filepath.Join(dir, "a.go"))
	cases := []struct {
		in    string
		paths int
		line  int
	}{
		{``, 0, 0},
		{`null`, 0, 0},
		{`  null  `, 0, 0},
		{fmt.Sprintf(`{"uri":%q,"range":{"start":{"line":3,"character":1}}}`, a), 1, 3},
		{fmt.Sprintf(`[{"uri":%q,"range":{"start":{"line":1}}},{"uri":"untitled:1"},{"bogus":true},7]`, a), 1, 1},
		{fmt.Sprintf(`[{"targetUri":%q,"targetRange":{"start":{"line":9}},"targetSelectionRange":{"start":{"line":4}}}]`, a), 1, 4},
		{`[`, 0, 0},
		{`"str"`, 0, 0},
	}
	for _, c := range cases {
		got := parseLocations(json.RawMessage(c.in))
		if len(got) != c.paths || (c.paths > 0 && got[0].rng.Start.Line != c.line) {
			t.Errorf("parseLocations(%s) = %+v", c.in, got)
		}
	}
}

func TestWriteSymbolsAndKinds(t *testing.T) {
	var b strings.Builder
	raw := `[{"name":"F","kind":12,"location":{"uri":"file:///x","range":{"start":{"line":6}}},"containerName":"pkg"},
		{"name":"T","kind":23,"detail":"struct{}","range":{"start":{"line":1}},"children":[{"name":"m","kind":6,"range":{"start":{"line":2}},"children":[{"name":"v","kind":13,"range":{"start":{"line":3}}}]}]},
		{"name":"Odd","kind":99,"range":{}}]`
	n := writeSymbols(&b, json.RawMessage(raw), 0, "/")
	out := b.String()
	for _, want := range []string{"F (Function) line 7 in pkg", "T (Struct) line 2 — struct{}", "  m (Method) line 3", "    v (Variable) line 4", "Odd (Symbol) line 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 5 {
		t.Errorf("count %d, want 5", n)
	}
	if writeSymbols(&b, json.RawMessage(`{"not":"array"}`), 0, "/") != 0 || writeSymbols(&b, nil, 0, "/") != 0 {
		t.Error("garbage should give 0")
	}
	for k, want := range map[int]string{-1: "Symbol", 0: "Symbol", 1: "File", 26: "TypeParameter", 27: "Symbol"} {
		if kindName(k) != want {
			t.Errorf("kindName(%d) = %q", k, kindName(k))
		}
	}
}

func TestClipAndPlural(t *testing.T) {
	if clip("short") != "short" || plural(1) != "" || plural(0) != "s" || plural(2) != "s" {
		t.Fatal("basics")
	}
	long := strings.Repeat("x", MaxResultChars+10)
	if c := clip(long); !strings.HasSuffix(c, "(result truncated)") || len(c) > MaxResultChars+30 {
		t.Fatalf("clip len %d", len(c))
	}
}

func TestFormatLocationsLongMultibyteLine(t *testing.T) {
	root := t.TempDir()
	m := NewManager(root, Config{})
	p := filepath.Join(m.Root(), "u.txt")
	writeFile(t, p, strings.Repeat("é", 300)+"\n")
	res := m.formatLocations(Result{}, []location{{path: p, rng: Range{Start: Position{Line: 0, Character: 5}}}}, true)
	if !utf8.ValidString(res.Result) {
		t.Fatalf("source excerpt cut inside a rune: %q", res.Result[len(res.Result)-10:])
	}
	if !strings.Contains(res.Result, "u.txt:1:6: é") || !strings.Contains(res.Result, "…") {
		t.Fatalf("got %q", res.Result)
	}
	// A file outside the folder: position only, never its text.
	out := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, out, "TOP SECRET\n")
	res = m.formatLocations(Result{}, []location{{path: Canonical(out)}}, true)
	if strings.Contains(res.Result, "TOP SECRET") {
		t.Fatalf("text from outside the folder: %q", res.Result)
	}
	if res := m.formatLocations(Result{}, nil, true); res.Result != "No results." {
		t.Fatalf("empty: %q", res.Result)
	}
}

// --- config helpers -------------------------------------------------------

func TestSection(t *testing.T) {
	s := map[string]any{"gopls": map[string]any{"ui": map[string]any{"x": 1}}, "flat": "v"}
	for _, c := range []struct {
		name string
		want string
	}{
		{"", `{"flat":"v","gopls":{"ui":{"x":1}}}`},
		{"gopls", `{"ui":{"x":1}}`},
		{"gopls.ui.x", `1`},
		{"gopls.missing", `null`},
		{"flat.deeper", `null`},
		{"nope", `null`},
	} {
		b, _ := json.Marshal(section(s, c.name))
		if string(b) != c.want {
			t.Errorf("section(%q) = %s, want %s", c.name, b, c.want)
		}
	}
	if section(nil, "") != nil || section(nil, "a") != nil {
		t.Error("nil settings")
	}
}

func TestSubst(t *testing.T) {
	t.Setenv("KARYA_T_SUBST", "envval")
	vars := map[string]string{"root": "/r", "home": "/h", "workspaceFolder": "/r"}
	for in, want := range map[string]string{
		"${root}/x":                "/r/x",
		"${home}${root}":           "/h/r",
		"${env:KARYA_T_SUBST}":     "envval",
		"${env:KARYA_T_UNSET_XYZ}": "",
		"${unknown}":               "${unknown}",
		"${root:extra}":            "${root:extra}",
		"$root":                    "$root",
		"${ root }":                "${ root }",
		"plain":                    "plain",
	} {
		if got := subst(in, vars); got != want {
			t.Errorf("subst(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateServerConfig(t *testing.T) {
	neg := -1
	for _, c := range []struct {
		cfg ServerConfig
		ok  bool
	}{
		{ServerConfig{Command: "x", ExtensionToLanguage: map[string]string{".x": "x"}}, true},
		{ServerConfig{Disabled: true}, true},
		{ServerConfig{Command: "  ", ExtensionToLanguage: map[string]string{".x": "x"}}, false},
		{ServerConfig{Command: "x", ExtensionToLanguage: map[string]string{"x": "x"}}, false},
		{ServerConfig{Command: "x", ExtensionToLanguage: map[string]string{".x": ""}}, false},
		{ServerConfig{Command: "x", ExtensionToLanguage: map[string]string{".x": "x"}, RequestTimeout: -1}, false},
		{ServerConfig{Command: "x", ExtensionToLanguage: map[string]string{".x": "x"}, MaxRestarts: &neg}, false},
	} {
		if err := validate(c.cfg); (err == nil) != c.ok {
			t.Errorf("validate(%+v) = %v", c.cfg, err)
		}
	}
}

func TestLoadConfigBrokenFilesNeverFatal(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	lookPath = func(string) (string, error) { return "/bin/x", nil }
	defer func() { lookPath = defaultLookPath }()
	writeFile(t, MachinePath(home), `{"lsp": `)
	writeFile(t, FolderPath(root), `{"lsp": {"gopls": "not an object", "other": {"disabled": "yes"}}}`)
	cfg := LoadConfig(home, root)
	all := strings.Join(cfg.Warnings, "\n")
	if !strings.Contains(all, "lsp_config_invalid") || !strings.Contains(all, "lsp.gopls: not an object") {
		t.Fatalf("warnings: %s", all)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "gopls" {
		t.Fatalf("servers: %+v", cfg.Servers)
	}
	// The folder disables the built-in gopls.
	writeFile(t, FolderPath(root), `{"lsp": {"gopls": {"disabled": true}}}`)
	writeFile(t, MachinePath(home), `{}`)
	if cfg := LoadConfig(home, root); len(cfg.Servers) != 0 {
		t.Fatalf("folder disable of gopls ignored: %+v", cfg.Servers)
	}
}

var defaultLookPath = lookPath

// --- diagnostics ----------------------------------------------------------

func TestFormatDiagnostics(t *testing.T) {
	root := t.TempDir()
	if FormatDiagnostics(root, nil, 5) != "" {
		t.Fatal("no sets, no block")
	}
	d := []Diagnostic{
		{Range: Range{Start: Position{Line: 9}}, Severity: 4, Message: "hint"},
		{Range: Range{Start: Position{Line: 5, Character: 2}}, Severity: 1, Message: " err b ", Source: "vet"},
		{Range: Range{Start: Position{Line: 1}}, Severity: 0, Message: "no severity"},
		{Range: Range{Start: Position{Line: 2}}, Severity: 7, Message: "bogus severity"},
		{Range: Range{Start: Position{Line: 0}}, Severity: 2, Message: "warn"},
	}
	out := FormatDiagnostics(root, []FileDiagnostics{
		{Path: filepath.Join(root, "sub", "a.go"), Diagnostics: d},
		{Path: "/elsewhere/b.go", Diagnostics: d[:1]},
	}, 3)
	for _, want := range []string{"sub/a.go:\n", "  2:1 Error: no severity\n", "  3:1 Error: bogus severity\n", "  6:3 Error: err b [vet]\n", "  … 2 more\n", "/elsewhere/b.go:\n  10:1 Hint: hint"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "no severity") > strings.Index(out, "err b") {
		t.Errorf("errors not sorted by line:\n%s", out)
	}
	if !strings.HasPrefix(out, "<diagnostics>") || !strings.HasSuffix(out, "</diagnostics>") {
		t.Errorf("not wrapped:\n%s", out)
	}
	if d[0].Message != "hint" {
		t.Error("input slice was reordered")
	}
}

func TestPublishedDropsStaleVersionsAndUnknownSessions(t *testing.T) {
	root := t.TempDir()
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	s := m.servers[0]
	p := filepath.Join(m.Root(), "a.fk")
	uri := PathToURI(p)
	s.setVersion(uri, 3)
	m.watching["s"] = map[string]string{p: ""}
	m.awaiting["s"] = map[string]bool{p: true}
	v := func(n int) *int { return &n }
	m.published(s, publishParams{URI: uri, Version: v(2), Diagnostics: []Diagnostic{{Message: "stale"}}})
	if len(m.Drain("s")) != 0 || !m.awaiting["s"][p] {
		t.Fatal("a set for an older version was delivered")
	}
	m.published(s, publishParams{URI: uri, Version: v(3), Diagnostics: []Diagnostic{{Message: "fresh"}}})
	if d := m.Drain("s"); len(d) != 1 || d[0].Diagnostics[0].Message != "fresh" || m.awaiting["s"][p] {
		t.Fatalf("fresh set: %+v", d)
	}
	// The same set again is not news; an empty set clears (and is not shown).
	m.published(s, publishParams{URI: uri, Diagnostics: []Diagnostic{{Message: "fresh"}}})
	if len(m.Drain("s")) != 0 {
		t.Fatal("a repeated set was delivered twice")
	}
	m.published(s, publishParams{URI: uri, Diagnostics: []Diagnostic{}})
	if len(m.Drain("s")) != 0 {
		t.Fatal("an empty set must not be shown")
	}
	// Not a file URI, or a file nobody edited: ignored.
	m.published(s, publishParams{URI: "untitled:1", Diagnostics: []Diagnostic{{Message: "x"}}})
	m.published(s, publishParams{URI: PathToURI(filepath.Join(m.Root(), "other.fk")), Diagnostics: []Diagnostic{{Message: "x"}}})
	if len(m.Drain("s")) != 0 {
		t.Fatal("unrelated publish delivered")
	}
	m.Forget("s")
	if m.watching["s"] != nil || m.awaiting["s"] != nil {
		t.Fatal("Forget left state")
	}
}

func TestWaitReturnsOnTimeoutAndCtx(t *testing.T) {
	m := NewManager(t.TempDir(), Config{})
	p := filepath.Join(m.Root(), "a.fk")
	m.awaiting["s"] = map[string]bool{p: true}
	start := time.Now()
	m.Wait(context.Background(), "s", []string{p}, 30*time.Millisecond)
	if time.Since(start) > 2*time.Second {
		t.Fatal("Wait ignored its timeout")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	m.Wait(ctx, "s", []string{"a.fk"}, time.Hour) // relative path resolves to the same file
	if time.Since(start) > 2*time.Second {
		t.Fatal("Wait ignored ctx")
	}
	m.Wait(context.Background(), "other", []string{p}, time.Hour) // nothing awaited: immediate
}

func TestServerForCaseAndUnknown(t *testing.T) {
	m := NewManager(t.TempDir(), Config{Servers: []ServerConfig{{Name: "f", Command: "x", ExtensionToLanguage: map[string]string{".fk": "fake"}}}})
	if !m.Handles("A.FK") || !m.Handles("dir/b.fk") {
		t.Error("extension match should ignore case")
	}
	if _, lang, err := m.serverFor("UP.FK"); err != nil || lang != "fake" {
		t.Errorf("lang for .FK = %q, %v", lang, err)
	}
	for _, p := range []string{"noext", "a.go", ".fk.bak", "fk"} {
		if m.Handles(p) {
			t.Errorf("Handles(%q)", p)
		}
	}
	if _, _, err := m.serverFor("x.go"); err == nil || !strings.Contains(err.Error(), ".fk") {
		t.Errorf("error should list configured extensions: %v", err)
	}
	if !m.Available() {
		t.Error("Available")
	}
	if NewManager(t.TempDir(), Config{}).Available() {
		t.Error("no servers, but Available")
	}
}

func TestEditedSkipsDisabledAndMissing(t *testing.T) {
	off := false
	m := NewManager(t.TempDir(), Config{Servers: []ServerConfig{
		{Name: "nodiag", Command: "x", ExtensionToLanguage: map[string]string{".nd": "x"}, Diagnostics: &off},
		{Name: "missing", Missing: "gone", ExtensionToLanguage: map[string]string{".ms": "x"}},
	}})
	defer m.Close()
	for _, p := range []string{"a.nd", "a.ms", "a.unknown"} {
		if m.Edited(context.Background(), "s", p) {
			t.Errorf("Edited(%q) = true", p)
		}
	}
	if len(m.awaiting) != 0 {
		t.Fatalf("waits registered for skipped files: %v", m.awaiting)
	}
}

// --- server lifecycle with the fake server --------------------------------

func TestSyncVersionsAndLRUReopen(t *testing.T) {
	root := t.TempDir()
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	s := m.servers[0]
	ctx := context.Background()
	path := func(i int) string { return filepath.Join(m.Root(), fmt.Sprintf("f%03d.fk", i)) }
	for i := 0; i < maxOpenDocs; i++ {
		writeFile(t, path(i), "x\n")
		if err := s.Sync(ctx, path(i), "fake", false, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Unchanged text: no new version. Changed: version 2.
	s.Sync(ctx, path(0), "fake", false, nil)
	if v := s.docVersion(PathToURI(path(0))); v != 1 {
		t.Fatalf("unchanged sync bumped the version to %d", v)
	}
	writeFile(t, path(0), "y\n")
	s.Sync(ctx, path(0), "fake", false, nil)
	if v := s.docVersion(PathToURI(path(0))); v != 2 {
		t.Fatalf("changed sync: version %d", v)
	}
	// f000 was just used, so opening one more evicts f001, the least recent.
	writeFile(t, path(maxOpenDocs), "x\n")
	s.Sync(ctx, path(maxOpenDocs), "fake", false, nil)
	if _, open := s.docText(PathToURI(path(0))); !open {
		t.Fatal("the most recently used doc was evicted")
	}
	if _, open := s.docText(PathToURI(path(1))); open {
		t.Fatal("the least recently used doc is still open")
	}
	if s.docVersion(PathToURI(path(1))) != 0 {
		t.Fatal("an evicted doc kept its version")
	}
	// Reopening an evicted doc starts again at version 1.
	s.Sync(ctx, path(1), "fake", false, nil)
	if v := s.docVersion(PathToURI(path(1))); v != 1 {
		t.Fatalf("reopened at version %d", v)
	}
	// A deleted file is closed; syncing it again is not an error.
	os.Remove(path(2))
	if err := s.Sync(ctx, path(2), "fake", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, open := s.docText(PathToURI(path(2))); open || s.docVersion(PathToURI(path(2))) != 0 {
		t.Fatal("deleted file still open")
	}
	s.dmu.Lock()
	n, l := len(s.docs), s.lru.Len()
	s.dmu.Unlock()
	if n != l || n > maxOpenDocs {
		t.Fatalf("docs=%d lru=%d", n, l)
	}
}

func TestSyncDirectoryIsError(t *testing.T) {
	root := t.TempDir()
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	d := filepath.Join(m.Root(), "dir.fk")
	os.Mkdir(d, 0o755)
	if err := m.servers[0].Sync(context.Background(), d, "fake", false, nil); err == nil {
		t.Fatal("syncing a directory should fail")
	}
}

func TestDoArgumentErrors(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, nil))
	defer m.Close()
	ctx := context.Background()
	for _, q := range []Query{
		{Operation: "hover"},
		{Operation: "hover", FilePath: "a.fk"},
		{Operation: "hover", FilePath: "a.fk", Line: 1},
		{Operation: "go_to_definition", FilePath: "a.fk", Line: 0, Character: 1},
		{Operation: "incoming_calls", FilePath: "a.fk", Line: -1, Character: 1},
		{Operation: "hover", FilePath: "missing.fk", Line: 1, Character: 1},
		{Operation: "HOVER", FilePath: "a.fk", Line: 1, Character: 1},
	} {
		if _, err := m.Do(ctx, q); err == nil {
			t.Errorf("%+v accepted", q)
		}
	}
	// Past the end of the line and file: still a valid request.
	if _, err := m.Do(ctx, Query{Operation: "hover", FilePath: "a.fk", Line: 99, Character: 99}); err != nil {
		t.Errorf("position past the end: %v", err)
	}
}

func TestShutdownThenUse(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, nil))
	if _, err := m.Do(context.Background(), Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 1}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	_, err := m.Do(context.Background(), Query{Operation: "hover", FilePath: "a.fk", Line: 1, Character: 1})
	if err == nil || !strings.Contains(err.Error(), "shut down") {
		t.Fatalf("after Close: %v", err)
	}
	m.Close() // twice is fine
}

func TestContentModifiedBackoffHonoursCtx(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.fk"), "x\n")
	m := NewManager(root, fakeConfig(t, map[string]string{"FAKE_LSP_CM": "3"}))
	m.SetBackoff(time.Hour)
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := m.Do(ctx, Query{Operation: "find_references", FilePath: "a.fk", Line: 1, Character: 1})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestHandleRequest(t *testing.T) {
	s := newServer(ServerConfig{Name: "x", Settings: map[string]any{"a": map[string]any{"b": 1}}}, "/root/dir", nil)
	res, rerr := s.handleRequest("workspace/configuration", json.RawMessage(`{"items":[{"section":"a.b"},{"section":"zz"},{}]}`))
	b, _ := json.Marshal(res)
	if rerr != nil || string(b) != `[1,null,{"a":{"b":1}}]` {
		t.Fatalf("configuration: %s %v", b, rerr)
	}
	res, _ = s.handleRequest("workspace/configuration", json.RawMessage(`garbage`))
	if b, _ := json.Marshal(res); string(b) != `[]` {
		t.Fatalf("garbage params: %s", b)
	}
	res, _ = s.handleRequest("workspace/applyEdit", nil)
	if m, _ := res.(map[string]any); m["applied"] != false {
		t.Fatalf("applyEdit must be refused: %v", res)
	}
	res, _ = s.handleRequest("workspace/workspaceFolders", nil)
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `"name":"dir"`) {
		t.Fatalf("folders: %s", b)
	}
	for _, m := range []string{"client/registerCapability", "window/workDoneProgress/create", "workspace/codeLens/refresh"} {
		if res, rerr := s.handleRequest(m, nil); res != nil || rerr != nil {
			t.Errorf("%s: %v %v", m, res, rerr)
		}
	}
	if _, rerr := s.handleRequest("something/else", nil); rerr == nil || rerr.Code != CodeMethodNotFound {
		t.Fatalf("unknown: %v", rerr)
	}
}

func TestHandleNotifyIgnoresOthersAndDisabled(t *testing.T) {
	got := 0
	off := false
	on := newServer(ServerConfig{Name: "x"}, "/", func(*Server, publishParams) { got++ })
	on.handleNotify("window/logMessage", json.RawMessage(`{}`))
	on.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`not json`))
	on.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":"file:///a","diagnostics":[]}`))
	dis := newServer(ServerConfig{Name: "y", Diagnostics: &off}, "/", func(*Server, publishParams) { got += 100 })
	dis.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":"file:///a","diagnostics":[]}`))
	if got != 1 {
		t.Fatalf("got %d", got)
	}
}

func TestSeverityName(t *testing.T) {
	for n, want := range map[int]string{0: "Error", 1: "Error", 2: "Warning", 3: "Info", 4: "Hint", 5: "Error", -3: "Error"} {
		if SeverityName(n) != want {
			t.Errorf("SeverityName(%d) = %q", n, SeverityName(n))
		}
	}
}

func TestRelTo(t *testing.T) {
	root := filepath.FromSlash("/a/b")
	for p, want := range map[string]string{
		filepath.FromSlash("/a/b/c/d.go"): "c/d.go",
		filepath.FromSlash("/a/x.go"):     filepath.FromSlash("/a/x.go"),
		filepath.FromSlash("/a/b"):        ".",
	} {
		if got := relTo(root, p); got != want {
			t.Errorf("relTo(%q) = %q, want %q", p, got, want)
		}
	}
}
