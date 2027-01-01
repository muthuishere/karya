// Package importer is "karya init": what the user already has from other
// agents. It reports what Karya reads on its own and copies the rest, from
// the user's home only, into one extension folder,
// ~/.karya/extensions/imported. That folder has the lowest precedence and
// deleting it undoes everything. No literal secret is copied.
package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/muthuishere/karya/core/extensions"
	"github.com/muthuishere/karya/core/providers"
)

// Env is what init looks at. The funcs are the machine's, swapped by tests.
type Env struct {
	Home, Root string
	Getenv     func(string) string
	LookPath   func(string) (string, error)
	HasKey     func(name string) bool           // a key in the vault or .env, by name
	Reachable  func(url string) bool            // a local model server answers
	AutoModel  func(*providers.Registry) string // the model to use when none is set
}

// Kinds of items.
const (
	KindMCP     = "mcp"
	KindAgent   = "agent"
	KindCommand = "command"
	KindSkill   = "skill"
)

// Found is one row of what is already there.
type Found struct {
	What   string `json:"what"`
	Detail string `json:"detail"`
}

// Item is one thing to import, one left out (Reason), or one to remove.
type Item struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Source string `json:"source,omitempty"`
	Note   string `json:"note,omitempty"`   // what the conversion dropped
	Reason string `json:"reason,omitempty"` // why it is left out

	files  map[string][]byte // path below the imported folder
	server map[string]any    // an MCP server
}

// Report is the plan. It holds names and paths, never a configured value.
type Report struct {
	Target  string   `json:"target"`
	Found   []Found  `json:"found"`
	Import  []Item   `json:"import"`
	Removed []Item   `json:"removed,omitempty"` // imported before, gone from its source
	Skipped []Item   `json:"skipped"`
	Trust   []string `json:"trust,omitempty"`  // what stays behind a trust step
	Config  string   `json:"config,omitempty"` // the config file to write, with Model as the default
	Model   string   `json:"model,omitempty"`
}

// Target is the folder init owns.
func Target(home string) string {
	return filepath.Join(home, ".karya", "extensions", extensions.Imported)
}

const (
	manifest = "sources.json"
	madeBy   = "karya init"
)

// Changes reports whether Apply would write or remove anything.
func (r *Report) Changes() bool {
	_, err := os.Lstat(r.Target)
	return len(r.Import) > 0 || err == nil || r.Model != ""
}

// Scan reads the machine and plans. It writes nothing.
func Scan(env Env) (*Report, error) {
	if env.Home == "" {
		return nil, errors.New("no home folder")
	}
	r := &Report{Target: Target(env.Home), Import: []Item{}, Skipped: []Item{}}
	found(env, r)
	planConfig(env, r)
	c := &collector{env: env, r: r, taken: map[string]string{}}
	c.have()
	c.agents()
	c.commands()
	c.mcp()
	c.skills()
	sortItems(r.Import)
	sortItems(r.Skipped)
	for _, old := range previous(r.Target) {
		if !slices.ContainsFunc(r.Import, func(i Item) bool { return i.Kind == old.Kind && i.Name == old.Name }) {
			r.Removed = append(r.Removed, old)
		}
	}
	return r, nil
}

func sortItems(s []Item) {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Kind != s[j].Kind {
			return s[i].Kind < s[j].Kind
		}
		return s[i].Name < s[j].Name
	})
}

// collector gathers items; taken is "kind:name" -> who has it.
type collector struct {
	env   Env
	r     *Report
	taken map[string]string
}

// add plans it unless its name is taken.
func (c *collector) add(it Item) {
	key := it.Kind + ":" + it.Name
	if by, ok := c.taken[key]; ok {
		c.skip(it, "already there: "+by)
		return
	}
	c.taken[key] = c.short(it.Source)
	c.r.Import = append(c.r.Import, it)
}

func (c *collector) skip(it Item, why string) {
	it.Reason, it.files, it.server, it.Note = why, nil, nil, ""
	c.r.Skipped = append(c.r.Skipped, it)
}

// short is path with the home folder written as ~.
func (c *collector) short(path string) string { return shortPath(c.env.Home, path) }

func shortPath(home, path string) string {
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}

func previous(target string) []Item {
	b, err := os.ReadFile(filepath.Join(target, manifest))
	if err != nil {
		return nil
	}
	var items []Item
	if json.Unmarshal(b, &items) != nil {
		return nil
	}
	return items
}

// ours reports whether target may be replaced: it is not there, or it is a
// folder init made.
func ours(target string) error {
	fi, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var meta struct {
		MadeBy string `json:"madeBy"`
	}
	b, _ := os.ReadFile(filepath.Join(target, "extension.json"))
	if !fi.IsDir() || json.Unmarshal(b, &meta) != nil || meta.MadeBy != madeBy {
		return fmt.Errorf("%s exists and was not made by karya init: move it away first", target)
	}
	return nil
}

// Apply builds the folder beside its place and swaps it in, so a run that
// fails leaves the old one. Only Target, the config file and temp files under
// ~/.karya are touched.
func Apply(env Env, r *Report) error {
	return errors.Join(writeImported(env, r), writeConfig(r))
}

func writeImported(env Env, r *Report) error {
	target := Target(env.Home)
	if err := ours(target); err != nil {
		return err
	}
	if len(r.Import) == 0 {
		return os.RemoveAll(target) // nothing left to import
	}
	base := filepath.Join(env.Home, ".karya")
	if err := os.MkdirAll(filepath.Join(base, "extensions"), 0o700); err != nil {
		return err
	}
	// Beside extensions/, not in it: a half-built folder must never load.
	next, err := os.MkdirTemp(base, ".imported-new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(next)
	files := map[string][]byte{}
	servers := map[string]any{}
	for _, it := range r.Import {
		for p, b := range it.files {
			files[p] = b
		}
		if it.server != nil {
			servers[it.Name] = it.server
		}
	}
	files["extension.json"] = jsonBytes(map[string]string{"name": "Imported", "madeBy": madeBy,
		"description": "What karya init copied from other agents. Delete this folder to undo."})
	files[manifest] = jsonBytes(r.Import)
	if len(servers) > 0 {
		files[".mcp.json"] = jsonBytes(map[string]any{"mcpServers": servers})
	}
	if _, err := os.Stat(filepath.Join(target, "disabled")); err == nil {
		files["disabled"] = nil // the user switched it off: it stays off
	}
	for p, b := range files {
		path := filepath.Join(next, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return err
		}
	}
	old := next + "-old"
	if err := os.Rename(target, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(next, target); err != nil {
		_ = os.Rename(old, target)
		return err
	}
	return os.RemoveAll(old)
}

func jsonBytes(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return b.Bytes()
}
