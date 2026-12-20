// Package lsptest is a fake language server for Karya's tests. It does not
// import core/lsp, so that package's own tests can use it.
package lsptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// Position and Range mirror LSP's.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

func readMsg(r *bufio.Reader) ([]byte, error) {
	n := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if n < 0 {
				continue
			}
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
			n, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeMsg(w io.Writer, b []byte) {
	fmt.Fprintf(w, "Content-Length: %d\r\n\r\n%s", len(b), b)
}

func pathToURI(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func uriToPath(u string) string {
	x, err := url.Parse(u)
	if err != nil {
		return ""
	}
	p := x.Path
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// Serve is a fake language server for tests (FAKE_LSP_PHASED=1: every
// set is followed by a second, larger one, as servers that check in phases do): publishes diagnostics on open/change (a stale set first, then
// one error per line containing BAD), answers definition/hover/references/
// symbols, asks the client for workspace/configuration, fails references
// with ContentModified FAKE_LSP_CM times, and exits on hover when
// FAKE_LSP_CRASH=1.
func Serve(in io.Reader, out io.Writer) {
	r := bufio.NewReader(in)
	var cfgAnswer atomic.Value
	cfgAnswer.Store("")
	cm := 0
	if v := os.Getenv("FAKE_LSP_CM"); v != "" {
		json.Unmarshal([]byte(v), &cm)
	}
	send := func(v any) {
		b, _ := json.Marshal(v)
		writeMsg(out, b)
	}
	var reqID int
	for {
		body, err := readMsg(r)
		if err != nil {
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		json.Unmarshal(body, &msg)
		reply := func(res any) { send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": res}) }
		if msg.Method == "" { // a response to our configuration request
			var vals []any
			json.Unmarshal(msg.Result, &vals)
			if len(vals) > 0 {
				b, _ := json.Marshal(vals[0])
				cfgAnswer.Store(string(b))
			}
			continue
		}
		var p struct {
			TextDocument struct {
				URI     string `json:"uri"`
				Version int    `json:"version"`
				Text    string `json:"text"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
			Position Position `json:"position"`
		}
		json.Unmarshal(msg.Params, &p)
		publish := func(uri string, version int, text string) {
			send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
				"params": map[string]any{"uri": uri, "version": version - 1, "diagnostics": []any{
					map[string]any{"range": Range{}, "severity": 1, "message": "stale"}}}})
			diags := []any{}
			for i, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "BAD") {
					diags = append(diags, map[string]any{"range": Range{Start: Position{Line: i, Character: 2}},
						"severity": 2, "source": "fake", "message": "found BAD"})
				}
			}
			send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
				"params": map[string]any{"uri": uri, "version": version, "diagnostics": diags}})
			if os.Getenv("FAKE_LSP_PHASED") == "1" { // a later phase adds a check result
				diags = append(diags, map[string]any{"range": Range{}, "severity": 1, "message": "late check"})
				send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
					"params": map[string]any{"uri": uri, "version": version, "diagnostics": diags}})
			}
		}
		switch msg.Method {
		case "initialize":
			reply(map[string]any{"capabilities": map[string]any{}})
		case "initialized":
			reqID++
			send(map[string]any{"jsonrpc": "2.0", "id": reqID, "method": "workspace/configuration",
				"params": map[string]any{"items": []any{map[string]any{"section": "fake.opt"}}}})
		case "textDocument/didOpen":
			publish(p.TextDocument.URI, p.TextDocument.Version, p.TextDocument.Text)
		case "textDocument/didChange":
			publish(p.TextDocument.URI, p.TextDocument.Version, p.ContentChanges[0].Text)
		case "textDocument/definition":
			reply([]any{map[string]any{"targetUri": p.TextDocument.URI,
				"targetSelectionRange": Range{Start: Position{Line: 0, Character: 5}}}})
		case "textDocument/references":
			if cm > 0 {
				cm--
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32801, "message": "content modified"}})
				continue
			}
			dir := filepath.Dir(uriToPath(p.TextDocument.URI))
			reply([]any{
				map[string]any{"uri": p.TextDocument.URI, "range": Range{Start: Position{Line: 1}}},
				map[string]any{"uri": pathToURI(filepath.Join(dir, "ignored", "x.fk")), "range": Range{}},
			})
		case "textDocument/hover":
			if os.Getenv("FAKE_LSP_CRASH") == "1" {
				os.Exit(3)
			}
			reply(map[string]any{"contents": map[string]any{"kind": "markdown",
				"value": "cfg=" + cfgAnswer.Load().(string) + " char=" + string(rune('0'+p.Position.Character))}})
		case "textDocument/documentSymbol":
			reply([]any{map[string]any{"name": "Outer", "kind": 23, "range": Range{}, "selectionRange": Range{},
				"children": []any{map[string]any{"name": "inner", "kind": 6, "range": Range{Start: Position{Line: 2}}, "selectionRange": Range{}}}}})
		case "shutdown":
			reply(nil)
		case "exit":
			return
		default:
			if len(msg.ID) > 0 {
				reply(nil)
			}
		}
	}
}
