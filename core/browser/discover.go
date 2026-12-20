// Package browser is Karya's small web layer: it finds a Chromium-family
// browser already installed on the machine, runs it headless with Karya's own
// profile, and drives it over the Chrome DevTools Protocol. No browser ships
// with Karya and no Node or Playwright is involved.
package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Found is an installed browser.
type Found struct {
	Name string // short id used for the profile dir: chrome, brave, chromium, edge
	Path string
}

// Discover returns the first installed Chromium-family browser. $KARYA_BROWSER
// (a path) wins. ok is false when none is installed.
func Discover() (Found, bool) {
	if p := os.Getenv("KARYA_BROWSER"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return Found{Name: nameOf(p), Path: p}, true
		}
	}
	for _, c := range candidates() {
		if filepath.IsAbs(c.Path) {
			if _, err := os.Stat(c.Path); err == nil {
				return c, true
			}
			continue
		}
		if p, err := exec.LookPath(c.Path); err == nil {
			return Found{Name: c.Name, Path: p}, true
		}
	}
	return Found{}, false
}

func candidates() []Found {
	switch runtime.GOOS {
	case "darwin":
		return []Found{
			{"chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
			{"chromium", "/Applications/Chromium.app/Contents/MacOS/Chromium"},
			{"brave", "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"},
			{"edge", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"},
		}
	case "windows":
		var out []Found
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			out = append(out,
				Found{"chrome", filepath.Join(root, `Google\Chrome\Application\chrome.exe`)},
				Found{"edge", filepath.Join(root, `Microsoft\Edge\Application\msedge.exe`)},
				Found{"brave", filepath.Join(root, `BraveSoftware\Brave-Browser\Application\brave.exe`)},
				Found{"chromium", filepath.Join(root, `Chromium\Application\chrome.exe`)},
			)
		}
		return out
	default:
		return []Found{
			{"chrome", "google-chrome"}, {"chrome", "google-chrome-stable"},
			{"chromium", "chromium"}, {"chromium", "chromium-browser"},
			{"brave", "brave-browser"}, {"edge", "microsoft-edge"},
		}
	}
}

func nameOf(p string) string {
	b := strings.ToLower(filepath.Base(p))
	for _, n := range []string{"brave", "edge", "chromium", "chrome"} {
		if strings.Contains(b, n) {
			return n
		}
	}
	return "custom"
}

// ProfileDir is Karya's own profile for a browser on this machine, separate
// from the user's everyday profiles (no logins, no history of theirs).
func ProfileDir(f Found) (string, error) {
	base := os.Getenv("KARYA_HOME")
	if base == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(h, ".karya")
	}
	return filepath.Join(base, "browser", f.Name), nil
}
