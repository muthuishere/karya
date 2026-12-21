package server

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
)

// loadSkillsQuietly loads skills and logs what is wrong with them as one line.
// Toolnexus logs a line for each skill whose name is taken and for each long
// description, dozens on a machine with many skills, at every start.
func loadSkillsQuietly(opts tn.LoadSkillsOptions) *tn.SkillSource {
	var src *tn.SkillSource
	withoutSkillLines(func() { src = tn.LoadSkillsWith(opts) })
	if s := skillProblems(src); s != "" {
		log.Printf("karyad: skills: %d loaded; %s", len(src.Skills), s)
	}
	return src
}

// skillLinesMu lets one load at a time change the log's writer: two at once
// would each put back what the other had set.
var skillLinesMu sync.Mutex

// withoutSkillLines runs load with toolnexus's lines about single skills left
// out of the log, and puts the log's writer back also when load panics.
func withoutSkillLines(load func()) {
	skillLinesMu.Lock()
	defer skillLinesMu.Unlock()
	w := log.Writer()
	defer log.SetOutput(w)
	log.SetOutput(skillLineFilter{w})
	load()
}

// skillLineFilter drops the lines skillProblems sums up; others pass.
type skillLineFilter struct{ w io.Writer }

func (f skillLineFilter) Write(p []byte) (int, error) {
	if i := bytes.Index(p, []byte("[toolnexus] ")); i >= 0 {
		l := p[i:]
		if bytes.HasPrefix(l, []byte("[toolnexus] duplicate skill name ")) ||
			bytes.HasPrefix(l, []byte("[toolnexus] skill ")) && bytes.Contains(l, []byte(" description is ")) {
			return len(p), nil
		}
	}
	return f.w.Write(p)
}

// skillProblems is "" when every skill loaded as it is. Skills skipped for
// another reason have no line of their own either, so they are counted too.
func skillProblems(src *tn.SkillSource) string {
	var dup, other, long []string
	name := func(loc string) string { return filepath.Base(filepath.Dir(loc)) }
	for _, s := range src.Skipped {
		if s.Reason == tn.SkipDuplicateName {
			dup = append(dup, name(s.Location))
		} else {
			other = append(other, fmt.Sprintf("%s: %s", name(s.Location), s.Reason))
		}
	}
	for _, s := range src.Warnings {
		long = append(long, name(s.Location))
	}
	var out []string
	add := func(what string, names []string) {
		if n := len(names); n > 0 {
			const show = 5
			if n > show {
				names = append(names[:show:show], fmt.Sprintf("and %d more", n-show))
			}
			out = append(out, fmt.Sprintf("%d %s (%s)", n, what, strings.Join(names, ", ")))
		}
	}
	add("skipped, their name is taken by an earlier one", dup)
	add("skipped as invalid", other)
	add(fmt.Sprintf("with a description over %d characters", tn.MaxSkillDescriptionChars), long)
	return strings.Join(out, "; ")
}
