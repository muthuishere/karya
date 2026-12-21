package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Operations the lsp tool offers.
var Operations = []string{"go_to_definition", "find_references", "hover", "document_symbol",
	"workspace_symbol", "go_to_implementation", "prepare_call_hierarchy", "incoming_calls", "outgoing_calls"}

// MaxResultChars caps a formatted result.
const MaxResultChars = 100_000

// Query is one lsp tool call. Line and Character are 1-based, as an
// editor shows them; Character counts characters, not bytes.
type Query struct {
	Operation string
	FilePath  string
	Line      int
	Character int
	Query     string
}

// Result is the formatted answer.
type Result struct {
	Operation   string `json:"operation"`
	Result      string `json:"result"`
	FilePath    string `json:"file_path,omitempty"`
	ResultCount int    `json:"result_count,omitempty"`
	FileCount   int    `json:"file_count,omitempty"`
}

type location struct {
	path string
	rng  Range
}

// Do runs q against the file's server, syncing the file from disk first
// (it may have changed through bash or a sub-agent since the last edit).
func (m *Manager) Do(ctx context.Context, q Query) (Result, error) {
	res := Result{Operation: q.Operation, FilePath: q.FilePath}
	known := false
	for _, op := range Operations {
		known = known || op == q.Operation
	}
	if !known {
		return res, fmt.Errorf("unknown operation %q (want one of: %s)", q.Operation, strings.Join(Operations, ", "))
	}
	var s *Server
	var path, lang string
	var err error
	if q.Operation == "workspace_symbol" && q.FilePath == "" {
		s, err = m.anyServer()
	} else {
		if q.FilePath == "" {
			return res, errors.New("file_path is required")
		}
		path = m.abs(q.FilePath)
		s, lang, err = m.serverFor(path)
	}
	if err != nil {
		return res, err
	}
	if path != "" {
		if _, err := os.Stat(path); err != nil {
			return res, fmt.Errorf("%s: %w", q.FilePath, err)
		}
		if err := s.Sync(ctx, path, lang, false, nil); err != nil {
			return res, err
		}
	}
	uri := PathToURI(path)
	td := map[string]any{"uri": uri}
	pos := func() (map[string]any, error) {
		if q.Line < 1 || q.Character < 1 {
			return nil, errors.New("line and character are 1-based and required for " + q.Operation)
		}
		text, _ := s.docText(uri)
		ch := runeColToUTF16(lineOf(text, q.Line-1), q.Character-1)
		return map[string]any{"textDocument": td, "position": Position{Line: q.Line - 1, Character: ch}}, nil
	}

	var raw json.RawMessage
	switch q.Operation {
	case "go_to_definition", "go_to_implementation", "find_references":
		p, err := pos()
		if err != nil {
			return res, err
		}
		method := map[string]string{"go_to_definition": "textDocument/definition",
			"go_to_implementation": "textDocument/implementation", "find_references": "textDocument/references"}[q.Operation]
		if q.Operation == "find_references" {
			p["context"] = map[string]any{"includeDeclaration": true}
		}
		if err := s.Request(ctx, method, p, &raw); err != nil {
			return res, err
		}
		locs := filterIgnored(m, ctx, parseLocations(raw), func(l location) string { return l.path })
		return m.formatLocations(res, locs, q.Operation == "find_references"), nil
	case "hover":
		p, err := pos()
		if err != nil {
			return res, err
		}
		var h struct {
			Contents json.RawMessage `json:"contents"`
		}
		if err := s.Request(ctx, "textDocument/hover", p, &h); err != nil {
			return res, err
		}
		text := strings.TrimSpace(hoverText(h.Contents))
		if text == "" {
			res.Result = fmt.Sprintf("No hover information at %d:%d.", q.Line, q.Character)
			return res, nil
		}
		res.Result, res.ResultCount, res.FileCount = clip(text), 1, 1
		return res, nil
	case "document_symbol":
		if err := s.Request(ctx, "textDocument/documentSymbol", map[string]any{"textDocument": td}, &raw); err != nil {
			return res, err
		}
		var b strings.Builder
		n := writeSymbols(&b, raw, 0, m.root)
		if n == 0 {
			res.Result = "No symbols in " + q.FilePath + "."
			return res, nil
		}
		res.Result = clip(fmt.Sprintf("%d symbol%s in %s:\n%s", n, plural(n), relTo(m.root, path), b.String()))
		res.ResultCount, res.FileCount = n, 1
		return res, nil
	case "workspace_symbol":
		if err := s.Request(ctx, "workspace/symbol", map[string]any{"query": q.Query}, &raw); err != nil {
			return res, err
		}
		var syms []struct {
			Name          string          `json:"name"`
			Kind          int             `json:"kind"`
			ContainerName string          `json:"containerName"`
			Location      json.RawMessage `json:"location"`
		}
		_ = json.Unmarshal(raw, &syms)
		type row struct {
			text string
			path string
		}
		var rows []row
		for _, sy := range syms {
			l := parseLocations(sy.Location)
			r := row{text: fmt.Sprintf("%s (%s)", sy.Name, kindName(sy.Kind))}
			if len(l) == 1 {
				r.path = l[0].path
				r.text += " " + relTo(m.root, l[0].path)
				if l[0].rng != (Range{}) {
					r.text += fmt.Sprintf(":%d", l[0].rng.Start.Line+1)
				}
			}
			if sy.ContainerName != "" {
				r.text += " in " + sy.ContainerName
			}
			rows = append(rows, r)
		}
		rows = filterIgnored(m, ctx, rows, func(r row) string { return r.path })
		if len(rows) == 0 {
			res.Result = fmt.Sprintf("No symbols match %q.", q.Query)
			return res, nil
		}
		files := map[string]bool{}
		var b strings.Builder
		fmt.Fprintf(&b, "%d symbol%s:\n", len(rows), plural(len(rows)))
		for _, r := range rows {
			files[r.path] = true
			b.WriteString(r.text + "\n")
		}
		res.Result, res.ResultCount, res.FileCount = clip(b.String()), len(rows), len(files)
		return res, nil
	default: // call hierarchy
		p, err := pos()
		if err != nil {
			return res, err
		}
		var items []json.RawMessage
		if err := s.Request(ctx, "textDocument/prepareCallHierarchy", p, &items); err != nil {
			return res, err
		}
		if len(items) == 0 {
			res.Result = fmt.Sprintf("No callable symbol at %d:%d.", q.Line, q.Character)
			return res, nil
		}
		if q.Operation == "prepare_call_hierarchy" {
			var b strings.Builder
			for _, it := range items {
				b.WriteString(m.callItem(it) + "\n")
			}
			res.Result, res.ResultCount, res.FileCount = clip(b.String()), len(items), 1
			return res, nil
		}
		method, field := "callHierarchy/incomingCalls", "from"
		if q.Operation == "outgoing_calls" {
			method, field = "callHierarchy/outgoingCalls", "to"
		}
		type call struct {
			text, path string
		}
		var calls []call
		for _, it := range items {
			var out []map[string]json.RawMessage
			if err := s.Request(ctx, method, map[string]any{"item": it}, &out); err != nil {
				return res, err
			}
			for _, c := range out {
				var ref struct {
					URI string `json:"uri"`
				}
				_ = json.Unmarshal(c[field], &ref)
				var ranges []Range
				_ = json.Unmarshal(c["fromRanges"], &ranges)
				t := m.callItem(c[field])
				if len(ranges) > 0 {
					var at []string
					for _, r := range ranges {
						at = append(at, fmt.Sprint(r.Start.Line+1))
					}
					t += " (call sites: lines " + strings.Join(at, ", ") + ")"
				}
				calls = append(calls, call{text: t, path: Canonical(URIToPath(ref.URI))})
			}
		}
		calls = filterIgnored(m, ctx, calls, func(c call) string { return c.path })
		if len(calls) == 0 {
			res.Result = "No " + strings.ReplaceAll(q.Operation, "_", " ") + "."
			return res, nil
		}
		files := map[string]bool{}
		var b strings.Builder
		fmt.Fprintf(&b, "%d %s:\n", len(calls), strings.ReplaceAll(q.Operation, "_", " "))
		for _, c := range calls {
			files[c.path] = true
			b.WriteString(c.text + "\n")
		}
		res.Result, res.ResultCount, res.FileCount = clip(b.String()), len(calls), len(files)
		return res, nil
	}
}

// anyServer picks a server for a workspace-wide query: a running one, else
// the first that can start.
func (m *Manager) anyServer() (*Server, error) {
	for _, s := range m.servers {
		if s.State() == StateRunning {
			return s, nil
		}
	}
	for _, s := range m.servers {
		if s.cfg.Missing == "" && s.State() != StateError {
			return s, nil
		}
	}
	return nil, errors.New("no language server is available; pass file_path to pick one")
}

func (m *Manager) callItem(raw json.RawMessage) string {
	var it struct {
		Name           string `json:"name"`
		Kind           int    `json:"kind"`
		Detail         string `json:"detail"`
		URI            string `json:"uri"`
		SelectionRange Range  `json:"selectionRange"`
	}
	_ = json.Unmarshal(raw, &it)
	t := fmt.Sprintf("%s (%s) %s:%d:%d", it.Name, kindName(it.Kind), relTo(m.root, Canonical(URIToPath(it.URI))),
		it.SelectionRange.Start.Line+1, it.SelectionRange.Start.Character+1)
	if it.Detail != "" {
		t += " — " + it.Detail
	}
	return t
}

// parseLocations reads null, a Location, Location[] or LocationLink[].
func parseLocations(raw json.RawMessage) []location {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var arr []json.RawMessage
	if raw[0] == '[' {
		_ = json.Unmarshal(raw, &arr)
	} else {
		arr = []json.RawMessage{raw}
	}
	var out []location
	for _, a := range arr {
		var l struct {
			URI                  string `json:"uri"`
			Range                Range  `json:"range"`
			TargetURI            string `json:"targetUri"`
			TargetSelectionRange Range  `json:"targetSelectionRange"`
		}
		if json.Unmarshal(a, &l) != nil {
			continue
		}
		if l.TargetURI != "" {
			l.URI, l.Range = l.TargetURI, l.TargetSelectionRange
		}
		if p := URIToPath(l.URI); p != "" {
			out = append(out, location{path: Canonical(p), rng: l.Range})
		}
	}
	return out
}

func (m *Manager) formatLocations(res Result, locs []location, withText bool) Result {
	if len(locs) == 0 {
		res.Result = "No results."
		return res
	}
	sort.SliceStable(locs, func(i, j int) bool {
		if locs[i].path != locs[j].path {
			return locs[i].path < locs[j].path
		}
		return locs[i].rng.Start.Line < locs[j].rng.Start.Line
	})
	files := map[string]string{}
	var order []string
	for _, l := range locs {
		if _, ok := files[l.path]; !ok {
			b, _ := os.ReadFile(l.path)
			files[l.path] = string(b)
			order = append(order, l.path)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d result%s in %d file%s:\n", len(locs), plural(len(locs)), len(order), plural(len(order)))
	for _, l := range locs {
		line := lineOf(files[l.path], l.rng.Start.Line)
		col := utf16ToRuneCol(line, l.rng.Start.Character) + 1
		fmt.Fprintf(&b, "%s:%d:%d", relTo(m.root, l.path), l.rng.Start.Line+1, col)
		if withText && relTo(m.root, l.path) != l.path { // source text only from files in the folder
			if t := strings.TrimSpace(line); t != "" {
				if len(t) > 200 {
					cut := 200
					for cut > 0 && !utf8.RuneStart(t[cut]) { // never split a rune
						cut--
					}
					t = t[:cut] + "…"
				}
				b.WriteString(": " + t)
			}
		}
		b.WriteByte('\n')
	}
	res.Result, res.ResultCount, res.FileCount = clip(b.String()), len(locs), len(order)
	return res
}

// hoverText flattens MarkupContent, MarkedString or MarkedString[].
func hoverText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		var parts []string
		for _, a := range arr {
			if t := hoverText(a); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	var mc struct {
		Kind     string `json:"kind"`
		Language string `json:"language"`
		Value    string `json:"value"`
	}
	if json.Unmarshal(raw, &mc) == nil {
		if mc.Language != "" {
			return "```" + mc.Language + "\n" + mc.Value + "\n```"
		}
		return mc.Value
	}
	return ""
}

// writeSymbols renders DocumentSymbol[] (nested) or SymbolInformation[];
// it returns how many it wrote.
func writeSymbols(b *strings.Builder, raw json.RawMessage, depth int, root string) int {
	var syms []struct {
		Name     string `json:"name"`
		Detail   string `json:"detail"`
		Kind     int    `json:"kind"`
		Range    Range  `json:"range"`
		Location *struct {
			Range Range `json:"range"`
		} `json:"location"`
		ContainerName string          `json:"containerName"`
		Children      json.RawMessage `json:"children"`
	}
	if json.Unmarshal(raw, &syms) != nil {
		return 0
	}
	n := 0
	for _, s := range syms {
		r := s.Range
		if s.Location != nil {
			r = s.Location.Range
		}
		fmt.Fprintf(b, "%s%s (%s) line %d", strings.Repeat("  ", depth), s.Name, kindName(s.Kind), r.Start.Line+1)
		if s.Detail != "" {
			b.WriteString(" — " + s.Detail)
		}
		if s.ContainerName != "" {
			b.WriteString(" in " + s.ContainerName)
		}
		b.WriteByte('\n')
		n++
		if len(s.Children) > 0 {
			n += writeSymbols(b, s.Children, depth+1, root)
		}
	}
	return n
}

var kinds = []string{"", "File", "Module", "Namespace", "Package", "Class", "Method", "Property", "Field",
	"Constructor", "Enum", "Interface", "Function", "Variable", "Constant", "String", "Number", "Boolean",
	"Array", "Object", "Key", "Null", "EnumMember", "Struct", "Event", "Operator", "TypeParameter"}

func kindName(k int) string {
	if k > 0 && k < len(kinds) {
		return kinds[k]
	}
	return "Symbol"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func clip(s string) string {
	if len(s) <= MaxResultChars {
		return s
	}
	return s[:MaxResultChars] + "\n… (result truncated)"
}

// filterIgnored drops items whose path git ignores (vendored or generated
// trees the user keeps out of the repo). Paths outside the root are kept;
// no git, or not a repository, keeps everything.
func filterIgnored[T any](m *Manager, ctx context.Context, items []T, pathOf func(T) string) []T {
	var inside []string
	seen := map[string]bool{}
	for _, it := range items {
		p := pathOf(it)
		if p == "" || seen[p] {
			continue
		}
		if r, err := filepath.Rel(m.root, p); err == nil && !strings.HasPrefix(r, "..") {
			seen[p] = true
			inside = append(inside, p)
		}
	}
	ignored := gitIgnored(ctx, m.root, inside)
	if len(ignored) == 0 {
		return items
	}
	out := items[:0:0]
	for _, it := range items {
		if !ignored[pathOf(it)] {
			out = append(out, it)
		}
	}
	return out
}

// gitIgnored runs `git check-ignore` over paths in batches of 50.
func gitIgnored(ctx context.Context, root string, paths []string) map[string]bool {
	out := map[string]bool{}
	for i := 0; i < len(paths); i += 50 {
		batch := paths[i:min(i+50, len(paths))]
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		// -z: without it git quotes and escapes a path with a backslash (every
		// path on Windows) or a letter outside ASCII, and nothing matched.
		cmd := exec.CommandContext(cctx, "git", "-C", root, "check-ignore", "-z", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Join(batch, "\x00") + "\x00")
		b, err := cmd.Output()
		cancel()
		var ee *exec.ExitError
		if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) {
			return out // not a repository, or no git: filter nothing
		}
		for _, p := range strings.Split(string(b), "\x00") {
			if p != "" {
				if !filepath.IsAbs(p) {
					p = filepath.Join(root, p)
				}
				out[Canonical(p)] = true
			}
		}
	}
	return out
}
