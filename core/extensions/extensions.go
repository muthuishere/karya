// Package extensions finds extension folders. An extension is a folder,
// ~/.karya/extensions/<name>/ (user) or <root>/.karya/extensions/<name>/
// (project), holding any of: skills/, agents/, commands/, karya.json (hooks)
// and .mcp.json (MCP servers), in the formats Karya already reads. Each
// loader reads those as one more root, below the user's and the project's
// own definitions.
package extensions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// Scopes.
const (
	ScopeUser    = "user"
	ScopeProject = "project"
)

// Imported is the user extension "karya init" writes. It is listed last, so
// every other definition of a name wins over it.
const Imported = "imported"

// Ext is one extension folder.
type Ext struct {
	Name        string `json:"name"` // the folder name
	Scope       string `json:"scope"`
	Dir         string `json:"dir"`
	Title       string `json:"title,omitempty"` // "name" in extension.json
	Description string `json:"description,omitempty"`
	Version     string `json:"version,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
	Problem     string `json:"problem,omitempty"`
}

// List returns every extension, user scope first, then project, by name
// within a scope. A name in both scopes is listed once, the user's: the
// project one is reported disabled with a problem. It never fails.
func List(home, root string) []Ext {
	var out []Ext
	seen := map[string]bool{}
	scan := func(scope, base string) {
		if base == "" {
			return
		}
		ents, err := os.ReadDir(filepath.Join(base, ".karya", "extensions"))
		if err != nil {
			return
		}
		names := make([]string, 0, len(ents))
		for _, e := range ents {
			if fi, err := os.Stat(filepath.Join(base, ".karya", "extensions", e.Name())); err == nil && fi.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			x := read(scope, filepath.Join(base, ".karya", "extensions", n), n)
			if seen[n] && !x.Disabled {
				x.Disabled, x.Problem = true, "shadowed by the user extension of the same name"
			}
			seen[n] = true
			out = append(out, x)
		}
	}
	scan(ScopeUser, home)
	if root != "" && (home == "" || filepath.Clean(root) != filepath.Clean(home)) {
		scan(ScopeProject, root)
	}
	slices.SortStableFunc(out, func(a, b Ext) int { return last(a) - last(b) })
	return out
}

func last(x Ext) int {
	if x.Scope == ScopeUser && x.Name == Imported {
		return 1
	}
	return 0
}

func read(scope, dir, name string) Ext {
	x := Ext{Name: name, Scope: scope, Dir: dir}
	if _, err := os.Stat(filepath.Join(dir, "disabled")); err == nil {
		x.Disabled = true
	}
	b, err := os.ReadFile(filepath.Join(dir, "extension.json"))
	if err != nil {
		return x
	}
	var meta struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Version     string `json:"version"`
		Disabled    bool   `json:"disabled"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		x.Problem = fmt.Sprintf("extension.json: %v", err)
		return x
	}
	x.Title, x.Description, x.Version = meta.Name, meta.Description, meta.Version
	x.Disabled = x.Disabled || meta.Disabled
	return x
}

// Active is List without the disabled ones.
func Active(home, root string) []Ext {
	var out []Ext
	for _, x := range List(home, root) {
		if !x.Disabled {
			out = append(out, x)
		}
	}
	return out
}

// Paths returns <ext>/<rel> for every active extension that has it, in List
// order (the first is the highest precedence among extensions).
func Paths(home, root, rel string) []string {
	var out []string
	for _, x := range Active(home, root) {
		p := filepath.Join(x.Dir, rel)
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}
