package codemode

import (
	"encoding/json"
	"strings"

	cm "github.com/muthuishere/clicodemode/codemode"
)

// argAliases maps the argument names other agents' tools use to Karya's own,
// per tool. A model trained on those sends file_path to write and the call
// fails with "path is required"; the meaning is clear, so Karya accepts it.
var argAliases = map[string]map[string]string{
	"write": {"file_path": "path", "filePath": "path", "filepath": "path"},
	"edit": {"file_path": "path", "filePath": "path", "filepath": "path",
		"old_string": "oldString", "old_str": "oldString", "new_string": "newString", "new_str": "newString",
		"replace_all": "replaceAll"},
	"read": {"file_path": "path", "filePath": "path", "filepath": "path"},
}

// RenameArgs returns a copy of a tool's args with aliased names renamed, or
// nil when nothing needed renaming. A name the tool really has always wins.
func RenameArgs(tool string, args map[string]any) map[string]any {
	var cp map[string]any
	for from, to := range argAliases[tool] {
		v, has := args[from]
		if !has {
			continue
		}
		if cp == nil {
			cp = make(map[string]any, len(args))
			for k, v := range args {
				cp[k] = v
			}
		}
		delete(cp, from)
		if _, exists := args[to]; !exists {
			cp[to] = v
		}
	}
	return cp
}

// renameOpArgs is RenameArgs for a script's tools.<name>(...) call, so the
// check before a run accepts what a direct call accepts. A tool whose own
// schema has the other name keeps it.
func renameOpArgs(eng *cm.Engine, op string, args any) any {
	tool, ok := strings.CutPrefix(op, "tools.")
	m, isObj := args.(map[string]any)
	if !ok || !isObj || argAliases[tool] == nil {
		return args
	}
	def, found := eng.Registry.Lookup(op)
	if !found {
		return args
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(def.InputSchema, &schema) != nil {
		return args
	}
	for from := range argAliases[tool] {
		if _, own := schema.Properties[from]; own {
			return args
		}
	}
	if fixed := RenameArgs(tool, m); fixed != nil {
		return fixed
	}
	return args
}
