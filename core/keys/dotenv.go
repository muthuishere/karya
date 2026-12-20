package keys

import (
	"os"
	"path/filepath"
	"strings"
)

// DotenvFiles are the .env files a bare NAME or dotenv:NAME is looked up in,
// in order. $XDG_CONFIG_HOME is honoured.
func DotenvFiles() []string {
	home, _ := os.UserHomeDir()
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	return []string{filepath.Join(cfg, "karya", ".env"), filepath.Join(home, ".karya", ".env")}
}

// dotenvLookup finds name in file (empty = the standard files).
func dotenvLookup(file, name string) (string, bool) {
	files := DotenvFiles()
	if file != "" {
		if rest, ok := strings.CutPrefix(file, "~/"); ok {
			home, _ := os.UserHomeDir()
			file = filepath.Join(home, rest)
		}
		files = []string{file}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if v, ok := ParseDotenv(string(b))[name]; ok {
			return v, true
		}
	}
	return "", false
}

// ParseDotenv reads KEY=VALUE lines: blank lines and # comments skipped,
// an optional "export ", and single or double quotes around the value.
func ParseDotenv(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		} else if q, ok := quotedThenComment(v); ok {
			v = q // KEY="value" # comment
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	return out
}

// quotedThenComment is the inside of a quoted value followed by a # comment.
func quotedThenComment(v string) (string, bool) {
	if len(v) < 2 || (v[0] != '"' && v[0] != '\'') {
		return "", false
	}
	j := strings.IndexByte(v[1:], v[0])
	if j < 0 || !strings.HasPrefix(strings.TrimSpace(v[j+2:]), "#") {
		return "", false
	}
	return v[1 : j+1], true
}
