package tui

// The one line a first start with no model configured shows.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/muthuishere/karya/core/providers"
)

const initHint = "new here? run karya init in a shell to reuse what your other coding agents have set up"

// firstStartHint is initHint on the very first start (no ~/.karya yet) with
// no model named anywhere; "" otherwise. Call it before anything writes
// ~/.karya.
func firstStartHint(home, root, model string, getenv func(string) string) string {
	if home == "" || model != "" || getenv("KARYA_MODEL") != "" || getenv("KARYA_BASE_URL") != "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(home, ".karya")); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if r, err := providers.Load(home, root); err != nil || r.Model != "" {
		return ""
	}
	return initHint
}
