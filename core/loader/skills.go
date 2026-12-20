package loader

import (
	"os"
	"path/filepath"
	"time"

	"github.com/muthuishere/karya/core/extensions"
	tn "github.com/muthuishere/toolnexus/golang"
)

// SkillDirs returns the skill roots that exist, project before user. Within
// a scope exactly one directory is used: .agents/skills wins, .claude/skills
// is the compatibility fallback, .opencode/skills the last resort. An
// existing-but-empty directory counts as absent so the fallback serves.
// Toolnexus keeps the first skill of a name, so the returned order is the
// precedence. Every extension's skills/ follows, lowest.
func SkillDirs(p Paths) []string {
	cands := [][]string{
		{ // project scope, preference order
			filepath.Join(p.Root, ".agents", "skills"),
			filepath.Join(p.Root, ".claude", "skills"),
			filepath.Join(p.Root, ".opencode", "skills"),
		},
		{ // user scope
			filepath.Join(p.Home, ".agents", "skills"),
			filepath.Join(p.Home, ".claude", "skills"),
			filepath.Join(p.Home, ".config", "opencode", "skills"),
		},
	}
	var out []string
	for _, group := range cands {
		for _, d := range group {
			if !dirExists(d) {
				continue
			}
			if !dirHasSkills(d) {
				continue // no skills here counts as absent: the fallback serves
			}
			out = append(out, d)
			break // one directory per scope
		}
	}
	// Extensions come last: a project or user skill of the same name wins.
	return append(out, extensions.Paths(p.Home, p.Root, "skills")...)
}

// dirHasSkills reports whether a directory holds at least one skill
// (a <name>/SKILL.md entry). Litter such as .DS_Store or stray files does
// not count: the fallback serves when there are no real skills.
func dirHasSkills(d string) bool {
	entries, err := os.ReadDir(d)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && fileExists(filepath.Join(d, e.Name(), "SKILL.md")) {
			return true
		}
	}
	return false
}

// SkillReport is the S7 measurement of one skills load.
type SkillReport struct {
	Loaded     int
	Skipped    []tn.SkillSkip // includes duplicate-name, which is expected precedence
	Elapsed    time.Duration
	Catalog    string // what the first prompt gains: names + descriptions only
	CatalogEst int    // estimated tokens of Catalog (bytes/4; no tokenizer)
}

// MeasureSkills loads skills through Toolnexus exactly as the toolkit does.
func MeasureSkills(dirs []string) SkillReport {
	start := time.Now()
	src := tn.LoadSkillsWith(tn.LoadSkillsOptions{Dirs: dirs})
	el := time.Since(start)
	cat := src.Prompt()
	return SkillReport{Loaded: len(src.Skills), Skipped: src.Skipped, Elapsed: el, Catalog: cat, CatalogEst: (len(cat) + 3) / 4}
}
