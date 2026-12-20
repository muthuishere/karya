package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/muthuishere/karya/term/internal/stage"
)

// multiFlag is a repeatable string flag (--file a --file b).
type multiFlag []string

func (f *multiFlag) String() string     { return strings.Join(*f, ",") }
func (f *multiFlag) Set(v string) error { *f = append(*f, v); return nil }

// stageFiles runs --file staging into dir and returns one note per file.
// Bad arguments are an error (exit 2); a file that fails alone is a note.
func stageFiles(ctx context.Context, dir string, pairs []string) ([]string, error) {
	specs, err := stage.Parse(pairs)
	if err != nil {
		return nil, err
	}
	st := stage.DefaultStore()
	var notes []string
	for _, r := range stage.Stage(ctx, dir, specs, st) {
		switch {
		case r.Err != nil:
			notes = append(notes, fmt.Sprintf("--file %s: not staged: %v", r.ID, r.Err))
		case r.Renamed:
			notes = append(notes, fmt.Sprintf("--file %s: saved as %s (%s already exists)", r.ID, r.Saved, r.Path))
		default:
			notes = append(notes, fmt.Sprintf("--file %s: saved as %s", r.ID, r.Saved))
		}
	}
	return notes, nil
}
