package loader

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestS7RealSkills is S7 on the user's own installed skills, read-only.
// It prints counts, timings and catalog size only — never skill bodies.
// Run: S7_REAL=1 go test ./loader -run S7Real -v   (S7_DIR overrides ~/.claude/skills)
func TestS7RealSkills(t *testing.T) {
	if os.Getenv("S7_REAL") == "" {
		t.Skip("set S7_REAL=1")
	}
	dir := os.Getenv("S7_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude", "skills")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "SKILL.md"))
	first := MeasureSkills([]string{dir})
	best := first.Elapsed
	var rep SkillReport
	for r := 0; r < 5; r++ {
		rep = MeasureSkills([]string{dir})
		if rep.Elapsed < best {
			best = rep.Elapsed
		}
	}
	t.Logf("S7-real: SKILL.md files=%d loaded=%d skipped=%d first=%v min-of-5=%v catalog=%d bytes, estimate ~%d tokens (bytes/4, NOT a tokenizer)",
		len(files), rep.Loaded, len(rep.Skipped), first.Elapsed, best, len(rep.Catalog), rep.CatalogEst)
	for _, s := range rep.Skipped {
		t.Logf("skipped %s: %s", filepath.Base(filepath.Dir(s.Location)), s.Reason)
	}
	if first.Elapsed > 50*time.Millisecond {
		t.Errorf("S7 bar: load %v > 50ms", first.Elapsed)
	}
}
