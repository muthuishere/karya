package server

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	mentionRe  = regexp.MustCompile("(^|[\\s(\\[])([\"']?)@([\"']?)")
	imageExtRe = regexp.MustCompile("(?i)\\.(?:png|jpe?g|gif|webp)")
	// rootedRe: a path promptImageFiles finds by itself.
	rootedRe = regexp.MustCompile("(?i)^(?:/|~/|[a-z]:\\\\|file://)")
)

// maxMention bounds how much of a line is tried as one file name.
const maxMention = 1024

// AttachMentions finds the images text mentions by a relative path
// ("@shot.png", as the terminal's @ menu inserts it) and names each by its
// full path, which is what gets an image attached (inlineimages.go) and what
// an agent running elsewhere can open. A path is looked up in dirs in order.
// notes say, for the user, which mentions could not be attached. Only text a
// person typed may go through here: "@x.png" in a tool's output or another
// agent's message is not a request to send a file.
func AttachMentions(dirs []string, text string) (out string, notes []string) {
	if len(dirs) == 0 || dirs[0] == "" {
		return text, nil
	}
	var b strings.Builder
	at, missing := 0, map[string]bool{}
	for {
		m := mentionRe.FindStringSubmatchIndex(text[at:])
		if m == nil {
			break
		}
		for i := range m {
			m[i] += at
		}
		start, body := m[4], text[m[1]:] // start: at the quote or the @
		quote := text[m[4]:m[5]] + text[m[6]:m[7]]
		b.WriteString(text[at:start])
		at = start
		name, full, n := mentionedImage(dirs, body, quote)
		if name == "" {
			b.WriteString(text[at:m[1]])
			at = m[1]
			continue
		}
		end := m[1] + n
		repl := ""
		if full != "" {
			for _, form := range []string{"@" + full, "@\"" + full + "\"", "@'" + full + "'"} {
				if fs := promptImageFiles(form); len(fs) == 1 && fs[0].path == full {
					repl = form
					break
				}
			}
		}
		if repl == "" {
			repl = text[start:end]
			why := "there is no such file in " + dirs[0]
			if full != "" {
				why = "its name has characters that cannot be sent"
			}
			if !missing[name] {
				missing[name] = true
				notes = append(notes, fmt.Sprintf("@%s was not sent as an image: %s. The model gets the name only.", name, why))
			}
		}
		b.WriteString(repl)
		at = end
	}
	if at == 0 {
		return text, nil
	}
	b.WriteString(text[at:])
	return b.String(), notes
}

// mentionedImage reads the image file named at the start of s, the text after
// an @. full is "" when dirs do not have it; name is "" when s names no
// relative image. n is how much of s the mention takes. A bare name may hold
// spaces, as the @ menu inserts it, when such a file exists.
func mentionedImage(dirs []string, s, quote string) (name, full string, n int) {
	s, _, _ = strings.Cut(s, "\n")
	if rootedRe.MatchString(s) {
		return "", "", 0
	}
	if quote != "" {
		i := strings.Index(s, quote[:1])
		if i < 0 || !imageExtRe.MatchString(filepath.Ext(s[:i])) {
			return "", "", 0
		}
		return s[:i], findImage(dirs, s[:i]), i + 1
	}
	if len(s) > maxMention {
		s = s[:maxMention]
	}
	for _, m := range imageExtRe.FindAllStringIndex(s, -1) {
		if !endsName(s[m[1]:]) {
			continue
		}
		c := s[:m[1]]
		if f := findImage(dirs, c); f != "" {
			return c, f, m[1]
		}
		if name == "" && !strings.ContainsFunc(c, unicode.IsSpace) {
			name, n = c, m[1]
		}
	}
	return name, "", n
}

// endsName reports whether a file name can end before rest: "shot.png," and
// "shot.png." do, "shot.png.bak" and "shot.pngs" do not.
func endsName(rest string) bool {
	word := func(s string) bool {
		r, _ := utf8.DecodeRuneInString(s)
		return s != "" && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
	}
	if word(rest) {
		return false
	}
	return rest == "" || !strings.ContainsRune(".-/\\", rune(rest[0])) || !word(rest[1:])
}

func findImage(dirs []string, name string) string {
	for _, d := range dirs {
		p := filepath.Join(d, filepath.FromSlash(name))
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// mentionDirs is where a file mentioned to a thread is looked up: the folder
// it works in. A worktree starts at the top of the repository, so for a
// session in a subfolder that subfolder's copy in the worktree comes first:
// it is the file the @ menu lists.
func (m ThreadMeta) mentionDirs(root string) []string {
	if m.Worktree == "" {
		return []string{root}
	}
	dirs := []string{m.Worktree}
	repo, err1 := filepath.EvalSymlinks(m.WorktreeRepo)
	real, err2 := filepath.EvalSymlinks(root)
	if err1 != nil || err2 != nil {
		return dirs
	}
	if rel, err := filepath.Rel(repo, real); err == nil && rel != "." && filepath.IsLocal(rel) {
		dirs = []string{filepath.Join(m.Worktree, rel), m.Worktree}
	}
	return dirs
}
