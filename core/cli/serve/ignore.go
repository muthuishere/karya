package serve

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// stateIgnore keeps what Karya writes while it runs out of git. What people
// share on purpose (karya.json, agents/, commands/, skills.json, extensions/,
// output-styles/, models.json, settings.json) is not listed.
const stateIgnore = `# Written by Karya: its own state in this folder. Edit it as you like.
.gitignore
karyad.log*
sessions/
prompts/
files/
file-history/
freehand/
handovers/
plans/
HANDOVER.md
exec-state.json
karya.local.json
session-models.json
session-names.json
session-styles.json
tool-usage.json
watches.json
`

// ignoreState writes <root>/.karya/.gitignore once. A file already there is
// the user's and stays.
func ignoreState(root string) error {
	f, err := os.OpenFile(filepath.Join(root, ".karya", ".gitignore"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(stateIgnore)
	return errors.Join(err, f.Close())
}
