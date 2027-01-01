package importer

// What Karya already reads, for the report, and the report as text.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/muthuishere/karya/core/extensions"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
)

// agentCLIs are the CLIs Karya can use as providers, and their binaries.
var agentCLIs = []struct{ id, bin string }{
	{"claude", "claude"}, {"codex", "codex"}, {"grok", "grok"}, {"copilot", "copilot"}, {"kimi", "kimi"},
	{"agy", "agy"}, {"opencode", "opencode"}, {"devin", "devin"},
}

var localServers = []struct{ name, url string }{
	{"Ollama", "http://127.0.0.1:11434/v1/models"}, {"LM Studio", "http://127.0.0.1:1234/v1/models"},
}

func found(env Env, r *Report) {
	add := func(what, detail string) {
		if detail == "" {
			detail = "none"
		}
		r.Found = append(r.Found, Found{what, detail})
	}
	short := func(p string) string { return shortPath(env.Home, p) }
	paths := loader.Paths{Home: env.Home, Root: env.Root}
	if env.Root == "" {
		paths.Root = env.Home
	}

	// rules: one file per scope
	used := map[string]bool{}
	var rules []string
	for _, s := range loader.LoadRules(paths) {
		used[s.Path] = true
		rules = append(rules, short(s.Path))
	}
	add("rules, read", strings.Join(rules, ", "))
	var unread []string
	for _, p := range []string{
		filepath.Join(env.Home, ".agents", "AGENTS.md"), filepath.Join(env.Home, ".config", "opencode", "AGENTS.md"),
		filepath.Join(env.Home, ".claude", "CLAUDE.md"), filepath.Join(env.Home, ".codex", "AGENTS.md"),
	} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && !used[p] {
			unread = append(unread, short(p))
		}
	}
	if len(unread) > 0 {
		add("rules, not read", strings.Join(unread, ", ")+" (one file per scope)")
	}

	// skills
	var skills []string
	for _, d := range loader.SkillDirs(paths) {
		if !strings.HasPrefix(d, Target(env.Home)) {
			skills = append(skills, fmt.Sprintf("%s (%d)", short(d), len(skillsIn(d))))
		}
	}
	add("skills, read", strings.Join(skills, ", "))

	// MCP servers
	res := userServers(env)
	by := map[string][]string{}
	for _, s := range res.Servers {
		by[short(s.Source)] = append(by[short(s.Source)], s.Name)
	}
	var mcp []string
	for src, n := range by {
		mcp = append(mcp, strings.Join(n, ", ")+" ("+src+")")
	}
	sort.Strings(mcp)
	add("MCP servers, read", strings.Join(mcp, "; "))

	// agent CLIs
	var clis []string
	for _, a := range agentCLIs {
		if _, err := env.LookPath(a.bin); err == nil {
			clis = append(clis, a.id)
		}
	}
	add("agent CLIs (providers)", strings.Join(clis, ", "))

	// provider keys, by name only
	reg, err := providers.Load(env.Home, paths.Root)
	if err != nil {
		add("provider keys", "the provider config cannot be read")
	} else {
		var ready, missing []string
		seen := map[string]bool{}
		for _, id := range reg.IDs() {
			name, kind := keyName(reg.P[id].Key)
			if reg.P[id].Disabled || name == "" || seen[name] {
				continue
			}
			seen[name] = true
			switch {
			case kind == "env" && env.Getenv(name) != "" || env.HasKey(name):
				ready = append(ready, name)
			default:
				missing = append(missing, name)
			}
		}
		sort.Strings(ready)
		sort.Strings(missing)
		add("keys, ready", strings.Join(ready, ", "))
		add("keys, missing", strings.Join(missing, ", "))
	}

	// local model servers
	var local []string
	for _, s := range localServers {
		state := "not running"
		if env.Reachable(s.url) {
			state = "running"
		}
		local = append(local, s.name+": "+state)
	}
	add("local models", strings.Join(local, ", "))

	if _, err := env.LookPath("crossmem"); err == nil {
		add("earlier sessions", "crossmem is installed: /resume-global lists other agents' sessions")
	} else {
		add("earlier sessions", "crossmem is not installed")
	}

	trust(env, paths, r)
}

// keyName is the variable or vault entry a key reference names. A literal or
// a command gives "": nothing of it is ever shown.
func keyName(ref string) (name, kind string) {
	for _, k := range []string{"env", "sec"} {
		if n, ok := strings.CutPrefix(ref, k+":"); ok && envName.MatchString(n) {
			return n, k
		}
	}
	return "", ""
}

// trust says what the project folder holds that init leaves where it is.
func trust(env Env, paths loader.Paths, r *Report) {
	if filepath.Clean(paths.Root) == filepath.Clean(env.Home) {
		return
	}
	var servers []string
	for _, s := range loader.LoadMCP(paths, nil).Servers {
		if s.Scope == loader.ScopeProject && s.Untrusted {
			servers = append(servers, s.Name)
		}
	}
	if len(servers) > 0 {
		r.Trust = append(r.Trust, fmt.Sprintf("this folder's MCP servers (%s) start only when trusted: start karya here, review with /mcp list, then /mcp trust", strings.Join(servers, ", ")))
	}
	hooks := projectHooks(paths.Root)
	for _, x := range extensions.Active(env.Home, paths.Root) {
		if x.Scope == extensions.ScopeProject && hasHooks(filepath.Join(x.Dir, "karya.json")) {
			hooks = true
		}
	}
	if hooks {
		r.Trust = append(r.Trust, "this folder has hooks; they run only when trusted: start karya here and run /hooks trust")
	}
}

func projectHooks(root string) bool {
	for _, p := range []string{filepath.Join(root, ".karya", "karya.json"), filepath.Join(root, ".claude", "settings.json"), filepath.Join(root, ".claude", "settings.local.json")} {
		if hasHooks(p) {
			return true
		}
	}
	return false
}

func hasHooks(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var f struct {
		Hooks map[string]any `json:"hooks"`
	}
	return json.Unmarshal(loader.StripJSONC(b), &f) == nil && len(f.Hooks) > 0
}

// Text is the report for a terminal.
func (r *Report) Text() string {
	var b strings.Builder
	b.WriteString("Found, and already used or ready:\n")
	for _, f := range r.Found {
		fmt.Fprintf(&b, "  %-24s %s\n", f.What, f.Detail)
	}
	rows := func(title string, items []Item, extra func(Item) string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		for _, i := range items {
			fmt.Fprintf(&b, "  %-8s %-24s %s\n", i.Kind, printable(i.Name), extra(i))
		}
	}
	home := filepath.Dir(filepath.Dir(filepath.Dir(r.Target)))
	from := func(i Item) string { return shortPath(home, i.Source) }
	rows("To import into "+shortPath(home, r.Target)+":", r.Import, func(i Item) string {
		if i.Note != "" {
			return from(i) + "  (" + i.Note + ")"
		}
		return from(i)
	})
	rows("To remove (gone from its source):", r.Removed, from)
	rows("Left out:", r.Skipped, func(i Item) string { return i.Reason + "  [" + from(i) + "]" })
	if r.Model != "" {
		fmt.Fprintf(&b, "\nTo write into %s:\n  %-8s %s\n", shortPath(home, r.Config), "model", r.Model)
	}
	if len(r.Import) == 0 {
		b.WriteString("\nNothing to import.\n")
	}
	for _, t := range r.Trust {
		fmt.Fprintf(&b, "\nNot imported: %s.\n", t)
	}
	return b.String()
}

// printable drops control characters: names come from other programs' files.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}
