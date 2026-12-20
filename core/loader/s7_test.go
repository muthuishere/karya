package loader

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestS7FiftySkills is spike S7: 50 Claude-shaped SKILL.md files in
// .claude/skills, including the frontmatter shapes #93 used to reject.
// Run with -v to see the numbers.
func TestS7FiftySkills(t *testing.T) {
	p := paths(t)
	root := filepath.Join(p.Root, ".claude", "skills")
	shapes := []func(i int) string{
		func(i int) string { // plain
			return fmt.Sprintf("---\nname: plain-%d\ndescription: Does task %d when the user asks for it.\n---\n# Body\n", i, i)
		},
		func(i int) string { // folded block scalar
			return fmt.Sprintf("---\nname: folded-%d\ndescription: >\n  Folded description %d that spans\n  two lines.\n---\nbody\n", i, i)
		},
		func(i int) string { // literal block, extra Claude keys, arrays
			return fmt.Sprintf("---\nname: literal-%d\ndescription: |\n  Literal %d.\n  Second line.\nallowed-tools: [Read, Bash]\nmetadata:\n  tags:\n    - a\n    - b\n---\nbody\n", i, i)
		},
		func(i int) string { // unquoted colon and hash: invalid YAML, rescued
			return fmt.Sprintf("---\nname: colon-%d\ndescription: Trigger: when X #%d happens, do Y: then Z\n---\nbody\n", i, i)
		},
		func(i int) string { // CRLF and quoted values
			return strings.ReplaceAll(fmt.Sprintf("---\nname: \"crlf-%d\"\ndescription: 'Quoted %d: with colon'\n---\nbody\n", i, i), "\n", "\r\n")
		},
	}
	for i := 0; i < 50; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("s%02d", i), "SKILL.md"), shapes[i%len(shapes)](i)+strings.Repeat("Body line.\n", 200))
	}
	dirs := SkillDirs(p)
	first := MeasureSkills(dirs).Elapsed // first load in this process (files just written, so page cache is warm)
	var best time.Duration
	var rep SkillReport
	for r := 0; r < 5; r++ {
		rep = MeasureSkills(dirs)
		if r == 0 || rep.Elapsed < best {
			best = rep.Elapsed
		}
	}
	t.Logf("S7: loaded=%d skipped=%d first=%v min-of-5=%v last=%v catalog=%d bytes ~%d tokens (bytes/4)", rep.Loaded, len(rep.Skipped), first, best, rep.Elapsed, len(rep.Catalog), rep.CatalogEst)
	for _, s := range rep.Skipped {
		t.Logf("skipped %s: %s %s", s.Location, s.Reason, s.Detail)
	}
	if rep.Loaded != 50 || len(rep.Skipped) != 0 {
		t.Fatalf("loaded %d skipped %d", rep.Loaded, len(rep.Skipped))
	}
	if first > 50*time.Millisecond {
		t.Fatalf("S7 bar: load %v > 50ms", first)
	}
}
