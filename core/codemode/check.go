package codemode

import (
	"fmt"
	"sort"
	"strings"

	cm "github.com/muthuishere/clicodemode/codemode"
	"github.com/muthuishere/clicodemode/js"
)

// Namespaces a script calls Karya through. Each is a global the session
// defines (see Globals).
var Namespaces = []string{"tools", "mcp", "skills", "agent", "web"}

// Op names for the helpers that are not tools.
const (
	OpShell    = "shell.run"     // the $ tag
	OpDescribe = "meta.describe" // describe(name)
	OpSleep    = "time.sleep"    // sleep(ms)
)

// Diagnostic is one problem found before a script runs.
type Diagnostic struct {
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Kind    string `json:"kind"` // syntax | unknown_op | bad_args | check
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

func (d Diagnostic) String() string {
	s := fmt.Sprintf("%d:%d: %s", d.Line, d.Col, d.Message)
	if d.Hint != "" {
		s += " (" + d.Hint + ")"
	}
	return s
}

// Call is one operation call written literally in a script.
type Call struct {
	Op   string         `json:"op"`
	Line int            `json:"line"`
	Col  int            `json:"col"`
	Args map[string]any `json:"args,omitempty"` // the literal parts; values known only at run time are left out
	// Literal: every argument is known before the script runs.
	Literal bool `json:"literal"`
}

// Analyze checks src before it runs: the engine's own check (syntax, ops.*
// and call("...") references, exec policy), then every call into a Karya
// namespace (tools.read(...), mcp.s.t(...)): the op must exist and its
// literal arguments must fit its schema. It returns the calls it can see,
// raw call() and ops.* included (for a dry run), and any problems; a script
// with problems must not run. lenient (may be nil) names namespace ops that
// exist only at run time, which are listed but not checked.
func Analyze(eng *cm.Engine, src string, lenient func(op string) bool) ([]Call, []Diagnostic) {
	const file = "<script>"
	prog, cds := eng.Compile(src, file)
	var diags []Diagnostic
	for _, d := range cds {
		if d.Severity != "error" {
			continue
		}
		kind := "check"
		if d.Kind == "syntax" {
			kind = "syntax"
		}
		diags = append(diags, Diagnostic{Line: d.Line, Col: d.Col, Kind: kind, Message: d.Message, Hint: Hint(d.Hint)})
	}
	if prog == nil {
		return nil, withSnippets(src, diags)
	}
	var calls []Call
	for _, sc := range prog.Calls() {
		op := sc.Operation
		ours := op == "" && inNamespace(sc.Callee)
		if ours {
			op = sc.Callee
		} else if op == "" {
			continue // console.log, arr.push, ...
		}
		args := sc.Args
		if args == nil {
			args = map[string]any{}
		}
		if ours {
			args = renameOpArgs(eng, op, args)
		}
		calls = append(calls, newCall(op, sc.Line, sc.Col, args))
		if !ours || lenient != nil && lenient(op) {
			continue // the engine checked ops.* and call() itself
		}
		for _, msg := range eng.ValidateArgs(op, args) {
			d := Diagnostic{Line: sc.Line, Col: sc.Col, Kind: "bad_args", Message: msg, Hint: fmt.Sprintf("describe(%q) shows its arguments", op)}
			if strings.HasPrefix(msg, "unknown operation") {
				d.Kind, d.Hint = "unknown_op", `describe("tools") lists what exists`
				if i := strings.Index(msg, " (did you mean "); i >= 0 {
					d.Message, d.Hint = msg[:i], strings.TrimSuffix(msg[i+2:], ")")
				}
			}
			diags = append(diags, d)
		}
	}
	// The helpers are not member calls: the $ tag, describe() and sleep().
	if ast, err := js.Parse(src, file); err == nil {
		js.Walk(ast, func(n js.Node) {
			switch x := n.(type) {
			case *js.Call:
				if id, ok := x.Callee.(*js.Ident); ok && (id.Name == "describe" || id.Name == "sleep") {
					op := OpDescribe
					if id.Name == "sleep" {
						op = OpSleep
					}
					calls = append(calls, Call{Op: op, Line: id.P().Line, Col: id.P().Col, Literal: true})
				}
			case *js.TaggedTemplate:
				if id, ok := x.Tag.(*js.Ident); ok && id.Name == "$" {
					c := Call{Op: OpShell, Line: x.P().Line, Col: x.P().Col, Literal: len(x.Tpl.Exprs) == 0}
					if c.Literal {
						c.Args = map[string]any{"command": strings.Join(shellParts(x.Tpl.Raws), "")}
					}
					calls = append(calls, c)
				}
			}
		})
	}
	sort.SliceStable(calls, func(i, j int) bool {
		if calls[i].Line != calls[j].Line {
			return calls[i].Line < calls[j].Line
		}
		return calls[i].Col < calls[j].Col
	})
	sort.SliceStable(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		return diags[i].Col < diags[j].Col
	})
	return calls, withSnippets(src, diags)
}

// Hint rewrites engine hints that name the engine's own CLI.
func Hint(h string) string {
	if strings.Contains(h, "code operations") || strings.Contains(h, "code describe") {
		return `describe("tools") lists the ops`
	}
	return h
}

func inNamespace(callee string) bool {
	root, _, ok := strings.Cut(callee, ".")
	if !ok {
		return false
	}
	for _, ns := range Namespaces {
		if root == ns {
			return true
		}
	}
	return false
}

func newCall(op string, line, col int, args any) Call {
	c := Call{Op: op, Line: line, Col: col}
	switch x := args.(type) {
	case cm.Unknown:
	case map[string]any:
		c.Literal = !hasUnknown(x)
		c.Args = map[string]any{}
		for k, v := range x {
			if _, u := v.(cm.Unknown); !u {
				c.Args[k] = v
			}
		}
	default:
		c.Literal = true
	}
	return c
}

func hasUnknown(v any) bool {
	switch x := v.(type) {
	case cm.Unknown:
		return true
	case map[string]any:
		for _, e := range x {
			if hasUnknown(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if hasUnknown(e) {
				return true
			}
		}
	}
	return false
}

// withSnippets adds the source line and a caret under the column.
func withSnippets(src string, ds []Diagnostic) []Diagnostic {
	lines := strings.Split(src, "\n")
	for i := range ds {
		d := &ds[i]
		if d.Line < 1 || d.Line > len(lines) {
			continue
		}
		l := strings.TrimRight(lines[d.Line-1], "\r")
		pad := ""
		if d.Col > 1 {
			pad = strings.Repeat(" ", min(d.Col-1, len(l)))
		}
		w := len(fmt.Sprint(d.Line))
		d.Snippet = fmt.Sprintf("%d | %s\n%s | %s^", d.Line, l, strings.Repeat(" ", w), pad)
	}
	return ds
}
