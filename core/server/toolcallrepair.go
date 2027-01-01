package server

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A model that knows call_tool{name, arguments} sometimes wraps a direct call
// the same way: bash {"arguments": "{\"command\": \"ls\"}"}. unwrapArguments
// returns the tool's own arguments when the wrapper holds a JSON object that
// fits its schema, or the answer to give when it is anything else: a bare
// string is not guessed to be a command. Both are nil for a call that is not
// wrapped. The permission ask, the hooks and the tool all get the result, so
// what is approved is what runs.
func unwrapArguments(t tn.Tool, args map[string]any) (map[string]any, *tn.ToolOverride) {
	wrapped, has := args["arguments"]
	name, named := args["name"]
	if !has || len(args) > 2 || (len(args) == 2 && !named) {
		return nil, nil
	}
	props, _ := t.InputSchema["properties"].(map[string]any)
	if _, own := props["arguments"]; own || props == nil {
		return nil, nil
	}
	if _, own := props["name"]; own && named { // its own argument, with a stray "arguments" beside it
		return nil, nil
	}
	inner, _ := wrapped.(map[string]any)
	if s, ok := wrapped.(string); ok {
		_ = json.Unmarshal([]byte(s), &inner) // not an object: inner stays nil
	}
	if fixed := normalizeArgs(t.Name, inner); fixed != nil {
		inner = fixed
	}
	required := requiredArgs(t)
	fits := inner != nil && (!named || name == t.Name)
	for k := range inner {
		_, known := props[k]
		fits = fits && known
	}
	for _, k := range required {
		_, set := inner[k]
		fits = fits && set
	}
	if fits {
		return maps.Clone(inner), nil
	}
	example := make([]string, len(required))
	for i, k := range required {
		example[i] = fmt.Sprintf("%q: ...", k)
	}
	if len(example) == 0 {
		example = []string{"..."}
	}
	return nil, &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: fmt.Sprintf(
		"%s: nothing ran. The arguments were put inside an \"arguments\" field, and what it holds is not a set of this tool's arguments. "+
			"Call %s with its own fields at the top level, as a JSON object: {%s}.", t.Name, t.Name, strings.Join(example, ", "))}}
}

// wrappedObject is the JSON object inside an "arguments" wrapper, or nil.
func wrappedObject(args map[string]any) map[string]any {
	inner, _ := args["arguments"].(map[string]any)
	if s, ok := args["arguments"].(string); ok {
		_ = json.Unmarshal([]byte(s), &inner)
	}
	return maps.Clone(inner)
}

func requiredArgs(t tn.Tool) []string {
	switch r := t.InputSchema["required"].(type) {
	case []string:
		return slices.Clone(r)
	case []any:
		var out []string
		for _, v := range r {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// sessionTool is the tool as session's model was given it: a freehand session
// has its own bash, with other argument names than the builtin.
func (e *Toolnexus) sessionTool(session, name string) (tn.Tool, bool) {
	e.cmu.Lock()
	sc := e.clients[session]
	e.cmu.Unlock()
	if sc != nil && sc.fh != nil {
		if tk := sc.fh.sent(); tk != nil {
			if t, ok := tk.Get(name); ok {
				return t, true
			}
		}
	}
	if tk := e.tk.Load(); tk != nil {
		return tk.Get(name)
	}
	return tn.Tool{}, false
}

// cutReplyCorrective replaces Toolnexus's corrective message on the wire. The
// reply it answers is dropped, and most often it was cut off at the output
// limit in the middle of the arguments: told only "not valid JSON", a model
// writes the same long call again.
const cutReplyCorrective = "Your previous tool call could not be used: its arguments were not a complete, valid JSON object. " +
	"This usually means your reply was cut off at the output limit while you were writing them: if the call was long, do not repeat it as it was, make it smaller (write a large file in several pieces). " +
	"Otherwise call the tool again with arguments that are a single valid JSON object matching its input schema."

// explainCorrective returns body with that message replaced, in copies: the
// stored history is not touched.
func explainCorrective(body map[string]any) map[string]any {
	msgs, _ := body["messages"].([]any)
	var out []any
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] != "user" || m["content"] != tn.StopRecoveryCorrective {
			continue
		}
		if out == nil {
			out = slices.Clone(msgs)
		}
		m = maps.Clone(m)
		m["content"] = cutReplyCorrective
		out[i] = m
	}
	if out != nil {
		body["messages"] = out
	}
	return body
}
