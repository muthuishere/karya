// Package loader discovers what the per-folder server starts with: the
// behavior prompt, rules files, skill roots and MCP servers. It owns
// filesystem discovery and normalization only; Toolnexus owns parsing skill
// bodies, MCP connections and the loop.
//
// Precedence everywhere is user, then project, then backend: a later scope
// wins a field or a name both set. Only the paths in the plan of record are
// read; there is no ancestor, nested, plugin or managed discovery.
package loader

import (
	"os"
	"path/filepath"
)

// Paths roots discovery. Both are explicit so nothing reads the process cwd.
type Paths struct {
	Root string // the working directory the server serves
	Home string // the user's home directory
}

// DefaultPaths uses root and the current user's home.
func DefaultPaths(root string) (Paths, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return Paths{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	return Paths{Root: abs, Home: home}, nil
}

// Scope labels where a record came from.
type Scope string

const (
	ScopeUser    Scope = "user"
	ScopeProject Scope = "project"
	ScopeBackend Scope = "backend"
)

// Config is everything discovered at startup.
type Config struct {
	Rules        []RuleSection
	SystemPrompt string
	SkillDirs    []string
	MCP          MCPResult
	Backend      *Backend
}

// Load runs every discovery step. backend may be nil. It never connects to
// MCP servers; that is the server's job, off the startup path.
func Load(p Paths, backend *Backend) Config {
	rules := LoadRules(p)
	return Config{
		Rules:        rules,
		SystemPrompt: SystemPrompt(rules, backend), // the environment is a session section now (server)
		SkillDirs:    SkillDirs(p),
		MCP:          LoadMCP(p, backend),
		Backend:      backend,
	}
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
