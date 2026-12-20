package server

import (
	"embed"
	"regexp"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// builtinFS holds the skills that ship inside Karya: builtin/<name>/SKILL.md.
// They are loaded as data skills ahead of the user's directories, so a
// user skill of the same name is the one skipped, and they are always
// listed in the prompt (pinned) so the model knows to load "karya" for
// questions about Karya itself.
//
//go:embed builtin/*/SKILL.md
var builtinFS embed.FS

var frontmatter = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?(.*)$`)

// builtinSkills parses the embedded SKILL.md files into SkillDefs.
func builtinSkills() []tn.SkillDef {
	var out []tn.SkillDef
	ents, _ := builtinFS.ReadDir("builtin")
	for _, e := range ents {
		b, err := builtinFS.ReadFile("builtin/" + e.Name() + "/SKILL.md")
		if err != nil {
			continue
		}
		m := frontmatter.FindStringSubmatch(string(b))
		if m == nil {
			continue
		}
		def := tn.SkillDef{Name: e.Name(), Content: strings.TrimSpace(m[2])}
		for _, line := range strings.Split(m[1], "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok {
				switch strings.TrimSpace(k) {
				case "name":
					def.Name = strings.TrimSpace(v)
				case "description":
					def.Description = strings.TrimSpace(v)
				}
			}
		}
		out = append(out, def)
	}
	return out
}

// builtinNames are the embedded skills' names, for pinning.
func builtinNames() []string {
	var out []string
	for _, d := range builtinSkills() {
		out = append(out, d.Name)
	}
	return out
}
