package importer

// Agents, commands and skills of other tools, rewritten in the form Karya
// reads. Frontmatter is rebuilt from the fields Karya knows, so hooks and
// anything else a file carries do not come along.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/muthuishere/karya/core/commands"
	"github.com/muthuishere/karya/core/loader"
)

var itemName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// Limits of what is copied.
const (
	maxDoc        = 1 << 20  // one agent or command
	maxSkill      = 16 << 20 // one skill folder
	maxSkillFiles = 400
)

// have marks the names the user already has in Karya's own places.
func (c *collector) have() {
	home := c.env.Home
	for _, f := range mdFiles(filepath.Join(home, ".karya", "agents")) {
		c.taken[KindAgent+":"+stem(f.path)] = c.short(f.path)
	}
	for _, n := range []string{"general", "explore", "advisor"} { // Karya's own
		c.taken[KindAgent+":"+n] = "Karya's built-in agent"
	}
	for _, f := range mdFiles(filepath.Join(home, ".karya", "commands")) {
		c.taken[KindCommand+":"+commandName(f.rel)] = c.short(f.path)
	}
	for _, d := range c.usedSkillDirs() {
		for _, s := range skillsIn(d) {
			c.taken[KindSkill+":"+s.name] = c.short(s.dir)
		}
	}
}

// usedSkillDirs are the user skill folders Karya already reads.
func (c *collector) usedSkillDirs() []string {
	var out []string
	target := Target(c.env.Home)
	for _, d := range loader.SkillDirs(loader.Paths{Home: c.env.Home, Root: c.env.Home}) {
		if !strings.HasPrefix(d, target+string(filepath.Separator)) {
			out = append(out, d)
		}
	}
	return out
}

type mdFile struct{ path, rel string }

// mdFiles lists the *.md files below dir, which may be a symlink.
func mdFiles(dir string) []mdFile {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil
	}
	var out []mdFile
	_ = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.EqualFold(filepath.Ext(p), ".md") {
			return nil
		}
		rel, _ := filepath.Rel(real, p)
		out = append(out, mdFile{filepath.Join(dir, rel), filepath.ToSlash(rel)})
		return nil
	})
	return out
}

func stem(path string) string { return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) }

func commandName(rel string) string {
	return strings.ReplaceAll(strings.TrimSuffix(rel, filepath.Ext(rel)), "/", ":")
}

var frontmatter = regexp.MustCompile(`(?s)^---\n(.*?)\n?---[ \t]*(?:\n|$)(.*)$`)

// readDoc splits a markdown file into frontmatter fields and body. ok is
// false when there is frontmatter that cannot be read: guessing at it could
// drop a restriction.
func readDoc(path string) (meta map[string]any, body string, why string) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, "", "unreadable"
	}
	if fi.Size() > maxDoc {
		return nil, "", "too large"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", "unreadable"
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(b), "\ufeff"), "\r\n", "\n")
	if knownKeys.MatchString(text) {
		return nil, "", "holds what looks like a literal key"
	}
	m := frontmatter.FindStringSubmatch(text)
	if m == nil {
		return map[string]any{}, text, ""
	}
	meta = map[string]any{}
	if yaml.Unmarshal([]byte(m[1]), &meta) == nil {
		return meta, m[2], ""
	}
	// Claude Code accepts "description: a: b", which is not YAML.
	meta = map[string]any{}
	last := ""
	for _, line := range strings.Split(m[1], "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.TrimLeft(line, " \t-") != line { // part of the key above
			if restricts[last] {
				return nil, "", "frontmatter cannot be read"
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return nil, "", "frontmatter cannot be read"
		}
		last = strings.TrimSpace(k)
		if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
			meta[last] = v
		} else if restricts[last] {
			return nil, "", "frontmatter cannot be read"
		}
	}
	return meta, m[2], ""
}

// restricts are the fields that limit what an agent or command may do.
var restricts = map[string]bool{"tools": true, "disallowedTools": true, "permission": true, "mode": true, "disable": true, "allowed-tools": true}

// oneLine is v as a single line of text.
func oneLine(v any) string {
	if v == nil {
		return ""
	}
	return strings.Join(strings.Fields(fmt.Sprint(v)), " ")
}

// karyaTools maps other agents' tool names, lower case, to Karya's.
var karyaTools = map[string]string{
	"read": "read", "write": "write", "edit": "edit", "multiedit": "edit", "patch": "apply_patch", "apply_patch": "apply_patch",
	"bash": "bash", "grep": "grep", "glob": "glob", "webfetch": "web_fetch", "web_fetch": "web_fetch",
	"websearch": "web_search", "web_search": "web_search", "notebookedit": "notebook_edit", "todowrite": "todowrite", "skill": "skill",
}

var allTools = []string{"read", "write", "edit", "apply_patch", "bash", "grep", "glob", "web_fetch", "web_search", "notebook_edit", "todowrite", "skill"}

func list(v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		out = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '[' || r == ']' })
	case []any:
		for _, x := range v {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

// agentTools is the agent's restriction in Karya's names: nil when the
// source has none. It only ever narrows: a name Karya does not have is left
// out, and a restriction that leaves nothing stays a restriction.
func agentTools(meta map[string]any) []string {
	var allow []string
	restricted := false
	denied := map[string]bool{}
	deny := func(n string) {
		restricted = true
		if k := karyaTools[strings.ToLower(n)]; k != "" {
			denied[k] = true
		}
		if k := strings.ToLower(n); k == "edit" || k == "write" {
			denied["apply_patch"] = true
		}
	}
	base := allTools
	switch t := meta["tools"].(type) {
	case nil:
	case map[string]any: // opencode: name -> on/off over every tool
		for n, on := range t {
			if on == false {
				deny(n)
			}
		}
	default: // Claude Code: the list of tools it may use
		restricted = true
		for _, n := range list(t) {
			if k := karyaTools[strings.ToLower(n)]; k != "" && !slices.Contains(allow, k) {
				allow = append(allow, k)
			}
		}
		base = allow
	}
	for _, n := range list(meta["disallowedTools"]) {
		deny(n)
	}
	if p, ok := meta["permission"].(map[string]any); ok { // opencode: anything but allow is not granted here
		for n, v := range p {
			if v != "allow" {
				deny(n)
			}
		}
	}
	if !restricted {
		return nil
	}
	out := []string{}
	for _, n := range base {
		if !denied[n] {
			out = append(out, n)
		}
	}
	return out
}

func (c *collector) agents() {
	home := c.env.Home
	oc := filepath.Join(home, ".config", "opencode")
	for _, dir := range []string{filepath.Join(home, ".claude", "agents"), filepath.Join(oc, "agent"), filepath.Join(oc, "agents")} {
		for _, f := range mdFiles(dir) {
			it := Item{Kind: KindAgent, Name: stem(f.path), Source: f.path}
			meta, body, why := readDoc(f.path)
			if why != "" {
				c.skip(it, why)
				continue
			}
			if n := oneLine(meta["name"]); n != "" {
				it.Name = n
			}
			switch {
			case !itemName.MatchString(it.Name):
				c.skip(it, "not a usable name")
				continue
			case meta["mode"] == "primary":
				c.skip(it, "a primary agent, not a sub-agent")
				continue
			case meta["disable"] == true:
				c.skip(it, "disabled there")
				continue
			case strings.TrimSpace(body) == "":
				c.skip(it, "no instructions")
				continue
			}
			var b strings.Builder
			fmt.Fprintf(&b, "---\nname: %s\n", it.Name)
			if d := oneLine(meta["description"]); d != "" {
				fmt.Fprintf(&b, "description: %s\n", d)
			}
			if tools := agentTools(meta); tools != nil {
				if len(tools) == 0 {
					tools = []string{"none"} // no tool has this name: it gets none
				}
				fmt.Fprintf(&b, "tools: %s\n", strings.Join(tools, ", "))
			}
			fmt.Fprintf(&b, "---\n%s", body)
			if m := oneLine(meta["model"]); m != "" && m != "inherit" {
				it.Note = "its model setting is left out: it runs on the session's model"
			}
			it.files = map[string][]byte{"agents/" + it.Name + ".md": []byte(b.String())}
			c.add(it)
		}
	}
}

// commandKeys are the frontmatter fields that mean the same in Karya.
var commandKeys = []string{"description", "argument-hint", "argument-names", "when_to_use", "allowed-tools", "disable-model-invocation", "user-invocable"}

func (c *collector) commands() {
	home := c.env.Home
	oc := filepath.Join(home, ".config", "opencode")
	for _, dir := range []string{filepath.Join(home, ".claude", "commands"), filepath.Join(oc, "command"), filepath.Join(oc, "commands")} {
		for _, f := range mdFiles(dir) {
			it := Item{Kind: KindCommand, Name: commandName(f.rel), Source: f.path}
			meta, body, why := readDoc(f.path)
			if why != "" {
				c.skip(it, why)
				continue
			}
			if !commands.ValidName(it.Name) {
				c.skip(it, "not a usable name")
				continue
			}
			keep := map[string]any{}
			for _, k := range commandKeys {
				if v, ok := meta[k]; ok {
					keep[k] = v
				}
			}
			text := body
			if len(keep) > 0 {
				fm, err := yaml.Marshal(keep)
				if err != nil {
					c.skip(it, "frontmatter cannot be read")
					continue
				}
				text = "---\n" + string(fm) + "---\n" + body
			}
			if _, err := commands.ParseText(text, f.path, it.Name, commands.ScopeUser); err != nil {
				c.skip(it, "Karya cannot read it: "+err.Error())
				continue
			}
			var notes []string
			if m := oneLine(meta["model"]); m != "" && m != "inherit" {
				notes = append(notes, "its model setting is left out")
			}
			if strings.Contains(body, "!`") {
				notes = append(notes, "Karya does not run its !`command` parts")
			}
			it.Note = strings.Join(notes, "; ")
			it.files = map[string][]byte{"commands/" + f.rel: []byte(text)}
			c.add(it)
		}
	}
}

type skillDir struct{ name, dir string }

// skillsIn lists the skills of one skills folder, hidden ones aside.
func skillsIn(dir string) []skillDir {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []skillDir
	for _, e := range ents {
		d := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		meta, _, why := readDoc(filepath.Join(d, "SKILL.md"))
		if why == "unreadable" {
			continue
		}
		name := e.Name()
		if n := oneLine(meta["name"]); n != "" {
			name = n
		}
		out = append(out, skillDir{name, d})
	}
	return out
}

// skipFile names files that hold credentials by convention.
var skipFile = regexp.MustCompile(`(?i)^(\.env(\..*)?|.*\.env|.*\.(pem|key|p12|pfx)|id_(rsa|ed25519|ecdsa)|credentials(\.json)?|\.netrc|\.npmrc)$`)

// skillFiles reads a skill folder. Links inside it are not followed.
func skillFiles(dir, dest string) (map[string][]byte, string) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "unreadable"
	}
	out := map[string][]byte{}
	size, why := 0, ""
	_ = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			why = "unreadable"
		case d.IsDir():
			if n := d.Name(); p != real && (n == ".git" || n == "node_modules" || n == "__pycache__" || n == ".venv") {
				return filepath.SkipDir
			}
			return nil
		case !d.Type().IsRegular() || skipFile.MatchString(d.Name()) || d.Name() == ".DS_Store":
			return nil
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				why = "unreadable"
				break
			}
			size += len(b)
			switch {
			case size > maxSkill || len(out) >= maxSkillFiles:
				why = "too large"
			case knownKeys.Match(b):
				why = "a file holds what looks like a literal key"
			default:
				rel, _ := filepath.Rel(real, p)
				out[dest+"/"+filepath.ToSlash(rel)] = b
			}
		}
		if why != "" {
			return filepath.SkipAll
		}
		return nil
	})
	return out, why
}

// skills imports the user skills that the one-folder rule leaves unread.
func (c *collector) skills() {
	home := c.env.Home
	used := c.usedSkillDirs()
	for _, dir := range []string{
		filepath.Join(home, ".agents", "skills"), filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".config", "opencode", "skills"), filepath.Join(home, ".codex", "skills"),
	} {
		if slices.Contains(used, dir) {
			continue
		}
		for _, s := range skillsIn(dir) {
			it := Item{Kind: KindSkill, Name: s.name, Source: s.dir}
			folder := filepath.Base(s.dir)
			if !itemName.MatchString(folder) {
				c.skip(it, "not a usable name")
				continue
			}
			files, why := skillFiles(s.dir, "skills/"+folder)
			if why != "" {
				c.skip(it, why)
				continue
			}
			it.files = files
			c.add(it)
		}
	}
}
