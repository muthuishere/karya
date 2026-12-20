package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

// ServerConfig declares one language server.
//
// Declarations live under "lsp" in the machine config, ~/.karya/karya.json:
//
//	{"lsp": {"tsserver": {
//	    "command": "typescript-language-server", "args": ["--stdio"],
//	    "extension_to_language": {".ts": "typescript", ".tsx": "typescriptreact"},
//	    "settings": {"typescript": {"format": {"enable": false}}},
//	    "request_timeout": 60000, "max_restarts": 3, "diagnostics": true}}}
//
// A folder's .karya/karya.json may only switch a server off
// ({"lsp": {"gopls": {"disabled": true}}}): a cloned repo must not be able
// to make Karya run a program, and command, args, env and settings (gopls
// build flags such as -toolexec) all can.
type ServerConfig struct {
	Name                string            `json:"-"`
	Command             string            `json:"command,omitempty"`
	Args                []string          `json:"args,omitempty"`
	Env                 map[string]string `json:"env,omitempty"`
	ExtensionToLanguage map[string]string `json:"extension_to_language,omitempty"`
	Settings            map[string]any    `json:"settings,omitempty"`
	InitOptions         any               `json:"initialization_options,omitempty"`
	StartupTimeout      int               `json:"startup_timeout,omitempty"` // ms; 0 = 30s
	RequestTimeout      int               `json:"request_timeout,omitempty"` // ms; 0 = 60s
	MaxRestarts         *int              `json:"max_restarts,omitempty"`    // nil = 3
	Diagnostics         *bool             `json:"diagnostics,omitempty"`     // nil = on
	Disabled            bool              `json:"disabled,omitempty"`

	// Builtin marks a server Karya ships knowledge of (gopls).
	Builtin bool `json:"-"`
	// Missing is why the command cannot be run ("" = it can).
	Missing string `json:"-"`
}

func (c ServerConfig) maxRestarts() int {
	if c.MaxRestarts == nil {
		return 3
	}
	return *c.MaxRestarts
}

func (c ServerConfig) diagnostics() bool { return c.Diagnostics == nil || *c.Diagnostics }

// Config is the merged set of servers, first match per extension wins.
type Config struct {
	Servers  []ServerConfig
	Warnings []string // lsp_config_invalid and duplicate-extension notes
}

// lookPath and homeDir are replaced in tests.
var (
	lookPath = exec.LookPath
	homeDir  = os.UserHomeDir
)

// goplsConfig is the built-in Go server: gopls from PATH, $GOBIN,
// $GOPATH/bin or ~/go/bin. Karya does not ship gopls.
func goplsConfig() ServerConfig {
	c := ServerConfig{Name: "gopls", Command: "gopls", Builtin: true,
		ExtensionToLanguage: map[string]string{".go": "go"}}
	if p, err := lookPath("gopls"); err == nil {
		c.Command = p
		return c
	}
	exe := "gopls"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	var dirs []string
	if d := os.Getenv("GOBIN"); d != "" {
		dirs = append(dirs, d)
	}
	for _, gp := range filepath.SplitList(os.Getenv("GOPATH")) {
		if gp != "" {
			dirs = append(dirs, filepath.Join(gp, "bin"))
		}
	}
	if h, err := homeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "go", "bin"))
	}
	for _, d := range dirs {
		p := filepath.Join(d, exe)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			c.Command = p
			return c
		}
	}
	c.Missing = "gopls is not on PATH or in ~/go/bin (install: go install golang.org/x/tools/gopls@latest)"
	return c
}

// MachinePath and FolderPath are the files LoadConfig reads (karya.json,
// shared with the provider registry; only the "lsp" key is read here).
func MachinePath(home string) string { return filepath.Join(home, ".karya", "karya.json") }
func FolderPath(root string) string  { return filepath.Join(root, ".karya", "karya.json") }

// LoadConfig merges the user's declarations (machine file), the built-in
// gopls and the folder's disables. Bad entries are skipped with an
// lsp_config_invalid warning, never fatal: a broken LSP entry must not stop
// the server.
func LoadConfig(home, root string) Config {
	var cfg Config
	warn := func(f string, a ...any) { cfg.Warnings = append(cfg.Warnings, fmt.Sprintf(f, a...)) }
	machine, err := readLSP(MachinePath(home))
	if err != nil {
		warn("lsp_config_invalid: %v", err)
	}
	folder, err := readLSP(FolderPath(root))
	if err != nil {
		warn("lsp_config_invalid: %v", err)
	}
	vars := map[string]string{"root": root, "workspaceFolder": root, "home": home}

	byName := map[string]ServerConfig{}
	var names []string
	for _, name := range sortedKeys(machine) {
		var c ServerConfig
		if err := json.Unmarshal(machine[name], &c); err != nil {
			warn("lsp_config_invalid: %s: lsp.%s: %v", MachinePath(home), name, err)
			continue
		}
		c.Name = name
		if name == "gopls" && c.Command == "" {
			// Refining the built-in (settings, timeouts, disabled) without
			// naming a command keeps the found binary.
			g := goplsConfig()
			c.Command, c.Missing, c.Builtin = g.Command, g.Missing, true
			if len(c.ExtensionToLanguage) == 0 {
				c.ExtensionToLanguage = g.ExtensionToLanguage
			}
		}
		if err := validate(c); err != nil {
			warn("lsp_config_invalid: %s: lsp.%s: %v", MachinePath(home), name, err)
			continue
		}
		c.Command = subst(c.Command, vars)
		for i, a := range c.Args {
			c.Args[i] = subst(a, vars)
		}
		for k, v := range c.Env {
			c.Env[k] = subst(v, vars)
		}
		if c.Missing == "" && !c.Builtin {
			if _, err := lookPath(c.Command); err != nil {
				c.Missing = fmt.Sprintf("%s: command %q not found", name, c.Command)
			}
		}
		byName[name] = c
		names = append(names, name)
	}
	if _, ok := byName["gopls"]; !ok {
		byName["gopls"] = goplsConfig()
		names = append(names, "gopls") // user declarations first: theirs win an extension
	}
	for _, name := range sortedKeys(folder) {
		var raw map[string]json.RawMessage
		if json.Unmarshal(folder[name], &raw) != nil {
			warn("lsp_config_invalid: %s: lsp.%s: not an object", FolderPath(root), name)
			continue
		}
		var off bool
		for k, v := range raw {
			if k != "disabled" {
				warn("lsp_config_invalid: %s: lsp.%s.%s: a folder config may only disable a server; declare servers in ~/.karya/karya.json", FolderPath(root), name, k)
				continue
			}
			_ = json.Unmarshal(v, &off)
		}
		if c, ok := byName[name]; ok && off {
			c.Disabled = true
			byName[name] = c
		}
	}
	owner := map[string]string{}
	for _, name := range names {
		c := byName[name]
		if c.Disabled {
			continue
		}
		var keep []string
		for _, ext := range sortedKeys(c.ExtensionToLanguage) {
			if prev, ok := owner[ext]; ok {
				if !c.Builtin {
					warn("lsp: %s: extension %s is already handled by %s", name, ext, prev)
				}
				continue
			}
			owner[ext] = name
			keep = append(keep, ext)
		}
		if len(keep) == 0 {
			continue
		}
		m := map[string]string{}
		for _, ext := range keep {
			m[ext] = c.ExtensionToLanguage[ext]
		}
		c.ExtensionToLanguage = m
		cfg.Servers = append(cfg.Servers, c)
	}
	return cfg
}

func validate(c ServerConfig) error {
	if c.Disabled {
		return nil
	}
	if strings.TrimSpace(c.Command) == "" {
		return errors.New("command is required")
	}
	if len(c.ExtensionToLanguage) == 0 {
		return errors.New("extension_to_language must name at least one extension")
	}
	for ext, lang := range c.ExtensionToLanguage {
		if !strings.HasPrefix(ext, ".") || lang == "" {
			return fmt.Errorf("extension_to_language: %q: %q (want \".ext\": \"languageId\")", ext, lang)
		}
	}
	if c.StartupTimeout < 0 || c.RequestTimeout < 0 || (c.MaxRestarts != nil && *c.MaxRestarts < 0) {
		return errors.New("timeouts and max_restarts may not be negative")
	}
	return nil
}

func readLSP(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil // missing or unreadable: the provider registry reports a broken file
	}
	var f struct {
		LSP map[string]json.RawMessage `json:"lsp"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return f.LSP, nil
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::([A-Za-z_][A-Za-z0-9_]*))?\}`)

// subst fills ${root} / ${workspaceFolder} / ${home} and ${env:NAME};
// anything else is left as written.
func subst(s string, vars map[string]string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		g := varRe.FindStringSubmatch(m)
		if g[1] == "env" && g[2] != "" {
			return os.Getenv(g[2])
		}
		if v, ok := vars[g[1]]; ok && g[2] == "" {
			return v
		}
		return m
	})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
