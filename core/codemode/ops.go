package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	cm "github.com/muthuishere/clicodemode/codemode"
	"github.com/muthuishere/clicodemode/js"
)

var badSeg = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// Segment turns a tool or server name into one op-name segment, keeping its
// case (a script names the real tool): any other character becomes "_", and
// it starts with a letter.
func Segment(s string) string {
	s = badSeg.ReplaceAllString(s, "_")
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z') {
		s = "x" + s
	}
	return s
}

// ShellQuote quotes s as one POSIX shell word.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@%+,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellCommand joins a $ template: the literal parts as written, every
// interpolated value quoted as one argument (an array as one argument per
// item, {raw: "..."} spliced unquoted).
func ShellCommand(parts []string, values []any) (string, error) {
	var b strings.Builder
	for i, p := range parts {
		b.WriteString(p)
		if i >= len(values) {
			continue
		}
		w, err := shellValue(values[i])
		if err != nil {
			return "", fmt.Errorf("value %d: %w", i+1, err)
		}
		b.WriteString(w)
	}
	return b.String(), nil
}

func shellValue(v any) (string, error) {
	switch x := v.(type) {
	case []any:
		ws := make([]string, 0, len(x))
		for _, e := range x {
			w, err := shellValue(e)
			if err != nil {
				return "", err
			}
			ws = append(ws, w)
		}
		return strings.Join(ws, " "), nil
	case map[string]any:
		if r, ok := x["raw"].(string); ok && len(x) == 1 {
			return r, nil
		}
		return "", fmt.Errorf("an object cannot be a shell argument (use {raw: \"...\"} to splice text unquoted)")
	case nil:
		return "", fmt.Errorf("null or undefined cannot be a shell argument")
	case string:
		return ShellQuote(x), nil
	case float64:
		return ShellQuote(strconv.FormatFloat(x, 'f', -1, 64)), nil
	default:
		return ShellQuote(fmt.Sprint(x)), nil
	}
}

// Globals are what a session defines for scripts: one read-only object per
// namespace over the engine's ops (tools.read, mcp.<server>.<tool>, ...) and
// the helpers $, describe and sleep. Build them again whenever the
// registry's revision changes, so late ops appear and removed ones go.
func Globals(eng *cm.Engine) map[string]js.Value {
	roots := map[string]*js.Object{}
	for _, ns := range Namespaces {
		roots[ns] = js.NewObject()
	}
	first := func(in []js.Value) any {
		if len(in) == 0 {
			return nil
		}
		return js.ToGo(in[0])
	}
	for _, op := range eng.Registry.Operations() {
		parts := strings.Split(op.Name, ".")
		cur := roots[parts[0]]
		if cur == nil || len(parts) < 2 {
			continue
		}
		for _, p := range parts[1 : len(parts)-1] {
			next, _ := cur.Get(p)
			o, ok := next.(*js.Object)
			if !ok {
				o = js.NewObject()
				cur.Set(p, o)
			}
			cur = o
		}
		cur.Set(parts[len(parts)-1], opFunc(eng, op.Name, first))
	}
	out := map[string]js.Value{}
	for ns, o := range roots {
		freeze(o)
		out[ns] = o
	}
	shell := opFunc(eng, OpShell, func(in []js.Value) any {
		var parts any = []any{}
		if len(in) > 0 {
			parts = js.ToGo(in[0])
			if s, ok := parts.(string); ok {
				parts = []any{s}
			}
		}
		values := make([]any, 0, len(in))
		for _, v := range in[min(1, len(in)):] {
			values = append(values, js.ToGo(v))
		}
		return map[string]any{"strings": parts, "values": values}
	})
	rawOf := rawGetter()
	out["$"] = &js.Builtin{Name: shell.Name, Fn: func(r *js.Runner, this js.Value, in []js.Value) (js.Value, error) {
		if _, isTag := firstArray(in); isTag && rawOf != nil {
			raw, err := r.Call(rawOf, in[0])
			if err != nil {
				return nil, err
			}
			if a, ok := raw.(*js.Array); ok { // called as a tag, not as $([...])
				var raws []string
				for _, e := range a.Elems {
					s, _ := e.(string)
					raws = append(raws, s)
				}
				parts := &js.Array{}
				for _, s := range shellParts(raws) {
					parts.Elems = append(parts.Elems, s)
				}
				in = append([]js.Value{parts}, in[1:]...)
			}
		}
		return shell.Fn(r, this, in)
	}}
	out["describe"] = opFunc(eng, OpDescribe, func(in []js.Value) any {
		name, _ := first(in).(string)
		return map[string]any{"name": name}
	})
	out["sleep"] = opFunc(eng, OpSleep, func(in []js.Value) any {
		return map[string]any{"ms": first(in)}
	})
	return out
}

func firstArray(in []js.Value) (*js.Array, bool) {
	if len(in) == 0 {
		return nil, false
	}
	a, ok := in[0].(*js.Array)
	return a, ok
}

// rawGetter is the script function (s) => s.raw: a template's source text is
// reachable only from script code.
func rawGetter() js.Value {
	x, err := js.ParseExpression("(s) => s.raw", "karya")
	if err != nil {
		return nil
	}
	it := js.New(context.Background(), js.Config{})
	defer it.Close()
	v, err := it.Eval(x, "karya")
	if err != nil {
		return nil
	}
	return v
}

// shellParts is a $ template's text as the shell should get it: the source
// as written, so \n in a printf or \b in a regex reaches the program, except
// that an escaped backtick or ${ loses its backslash.
func shellParts(raws []string) []string {
	out := make([]string, len(raws))
	for i, s := range raws {
		out[i] = strings.NewReplacer("\\`", "`", "\\${", "${").Replace(s)
	}
	return out
}

// opFunc is a script function that starts op as the engine's ops.* would:
// counted, its arguments checked against the schema, then run as a promise
// on the calling run's context.
func opFunc(eng *cm.Engine, name string, toArgs func([]js.Value) any) *js.Builtin {
	return &js.Builtin{Name: name, Fn: func(r *js.Runner, _ js.Value, in []js.Value) (js.Value, error) {
		if err := r.CountOp(); err != nil {
			return nil, err
		}
		a := toArgs(in)
		if a == nil {
			a = map[string]any{}
		}
		a = renameOpArgs(eng, name, a)
		if errs := eng.ValidateArgs(name, a); len(errs) > 0 {
			return nil, typeError(strings.Join(errs, "; "))
		}
		op, ok := eng.Registry.Lookup(name)
		args, isObj := a.(map[string]any)
		if !ok || !isObj {
			return nil, typeError("unknown operation " + name)
		}
		return r.Interp().HostPromise(func(ctx context.Context) (js.Value, error) {
			out, err := op.Handler(ctx, args)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			return toJS(out)
		}), nil
	}}
}

// toJS makes a handler result a script value; anything but plain JSON data
// goes through JSON.
func toJS(out any) (js.Value, error) {
	switch out.(type) {
	case nil, bool, string, float64, int, int64, []any, map[string]any:
		return js.FromGo(out), nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return js.ParseJSON(b)
}

func typeError(msg string) error {
	o := js.NewObject()
	o.Set("name", "TypeError")
	o.Set("message", msg)
	return &js.Throw{Value: o}
}

func freeze(o *js.Object) {
	o.Frozen = true
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		if c, ok := v.(*js.Object); ok {
			freeze(c)
		}
	}
}
