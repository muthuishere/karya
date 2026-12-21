package diskaccess

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const tccDB = "Library/Application Support/com.apple.TCC/TCC.db"

// protectedFiles exist on every Mac and are readable only with Full Disk
// Access. Opening one never shows a permission prompt (a folder such as
// ~/Documents would, and would block until it is answered). The account's
// real home is used, not $HOME, which a script may have pointed elsewhere.
func protectedFiles() []string {
	var out []string
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		out = append(out, filepath.Join(u.HomeDir, tccDB))
	}
	return append(out, filepath.Join("/", tccDB))
}

// Check opens a protected file (it reads nothing from it) and names the app
// this process is charged to.
func Check() Result {
	r := probe(protectedFiles(), func(p string) error {
		f, err := os.Open(p)
		if err == nil {
			f.Close()
		}
		return err
	})
	r.App = Bundle(responsiblePath(os.Getpid()))
	return r
}

// probe takes the first file that settles it. macOS refuses with EPERM;
// EACCES is ordinary file permissions and a missing file says nothing.
func probe(files []string, open func(string) error) Result {
	var last error
	for _, p := range files {
		err := open(p)
		switch {
		case err == nil:
			return Result{Status: Granted}
		case errors.Is(err, syscall.EPERM):
			return Result{Status: Denied}
		}
		last = err
	}
	detail := "no protected file to try"
	var pe *fs.PathError
	if errors.As(last, &pe) {
		detail = pe.Err.Error()
	} else if last != nil {
		detail = last.Error()
	}
	return Result{Status: Unknown, Detail: detail}
}

// SurvivesUpdate says whether a permission given to app is still valid after
// app is updated: macOS stores the app's signing requirement with it, and an
// ad-hoc signature's requirement is the hash of that exact build. known is
// false when the signature could not be read.
func SurvivesUpdate(app string) (survives, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "-r-", app).CombinedOutput()
	if err != nil {
		return false, false
	}
	return requirementSurvives(string(out))
}

func requirementSurvives(codesign string) (survives, known bool) {
	_, req, ok := strings.Cut(codesign, "designated => ")
	if !ok {
		return false, false
	}
	return !strings.HasPrefix(req, "cdhash "), true
}
