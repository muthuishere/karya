package lsp

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// PathToURI is a file:// URI for an absolute path.
func PathToURI(path string) string {
	p := filepath.ToSlash(path)
	if runtime.GOOS == "windows" && !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x -> /C:/x
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// URIToPath is the local path of a file:// URI ("" for anything else).
func URIToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// Canonical is an absolute path with symlinks resolved where it exists
// (macOS hands out /var/... for /private/var/...), so a server's URIs and
// Karya's paths compare equal.
func Canonical(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	// A file that does not exist yet: resolve its directory.
	if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(r, filepath.Base(abs))
	}
	return abs
}

// runeColToUTF16 converts a 0-based rune column on line to UTF-16 units.
func runeColToUTF16(line string, col int) int {
	n := 0
	for _, r := range line {
		if col <= 0 {
			break
		}
		n += len(utf16.Encode([]rune{r}))
		col--
	}
	return n + col // past the end: keep the excess
}

// utf16ToRuneCol converts a UTF-16 column on line back to runes.
func utf16ToRuneCol(line string, u int) int {
	n := 0
	for len(line) > 0 && u > 0 {
		r, size := utf8.DecodeRuneInString(line)
		u -= len(utf16.Encode([]rune{r}))
		line = line[size:]
		n++
	}
	return n + max(u, 0)
}

// lineOf is line i (0-based) of text, without its newline.
func lineOf(text string, i int) string {
	for ; i > 0; i-- {
		j := strings.IndexByte(text, '\n')
		if j < 0 {
			return ""
		}
		text = text[j+1:]
	}
	if j := strings.IndexByte(text, '\n'); j >= 0 {
		text = text[:j]
	}
	return strings.TrimSuffix(text, "\r")
}
