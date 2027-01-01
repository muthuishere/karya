package importer

// Codex's MCP servers (~/.codex/config.toml). Claude Code's and opencode's
// user servers are read by Karya as they are.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/muthuishere/karya/core/loader"
)

type codexServer struct {
	Command       string            `toml:"command"`
	Args          []string          `toml:"args"`
	Env           map[string]string `toml:"env"`
	Cwd           string            `toml:"cwd"`
	URL           string            `toml:"url"`
	BearerEnv     string            `toml:"bearer_token_env_var"`
	HTTPHeaders   map[string]string `toml:"http_headers"`
	EnvHeaders    map[string]string `toml:"env_http_headers"`
	Enabled       *bool             `toml:"enabled"`
	EnabledTools  []string          `toml:"enabled_tools"`
	DisabledTools []string          `toml:"disabled_tools"`
	BearerLiteral string            `toml:"bearer_token"`
}

// userServers are the servers Karya reads from the user's own files.
func userServers(env Env) loader.MCPResult {
	// Root = Home: only user files count here, a project's stay behind trust.
	res := loader.LoadMCP(loader.Paths{Home: env.Home, Root: env.Home}, nil)
	target := Target(env.Home) + string(filepath.Separator)
	var keep []loader.MCPServer
	for _, s := range res.Servers {
		if !strings.HasPrefix(s.Source, target) {
			keep = append(keep, s)
		}
	}
	res.Servers = keep
	return res
}

func (c *collector) mcp() {
	for _, s := range userServers(c.env).Servers {
		c.taken[KindMCP+":"+s.Name] = c.short(s.Source)
	}
	path := filepath.Join(c.env.Home, ".codex", "config.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cfg struct {
		Servers map[string]codexServer `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		// The parser's message may quote the file: leave it out.
		c.skip(Item{Kind: KindMCP, Name: "(all)", Source: path}, "the file cannot be read as TOML")
		return
	}
	var names []string
	for n := range cfg.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s := cfg.Servers[n]
		it := Item{Kind: KindMCP, Name: n, Source: path}
		switch {
		case !itemName.MatchString(n):
			c.skip(Item{Kind: KindMCP, Name: "(unnamed)", Source: path}, "not a usable name")
		case s.Enabled != nil && !*s.Enabled:
			c.skip(it, "disabled in Codex")
		case s.Command == "" && s.URL == "":
			c.skip(it, "no command or url")
		default:
			if why := secretIn(s); why != "" {
				c.skip(it, why+": add it by hand with an environment reference")
				continue
			}
			it.server = convertServer(s)
			c.add(it)
		}
	}
}

// secretIn says where s holds a literal secret, naming the field only.
func secretIn(s codexServer) string {
	literal := func(where, name string) string {
		return fmt.Sprintf("%s %s holds what looks like a literal key", where, name)
	}
	if s.BearerLiteral != "" {
		return "bearer_token holds a literal key"
	}
	for _, k := range sortedKeys(s.Env) {
		if secretValue(k, s.Env[k]) {
			return literal("env", safeName(k))
		}
	}
	for _, k := range sortedKeys(s.HTTPHeaders) {
		if secretValue(k, s.HTTPHeaders[k]) {
			return literal("header", safeName(k))
		}
	}
	if i := secretArgs(append([]string{s.Command}, s.Args...)); i == 1 {
		return "the command holds what looks like a literal key"
	} else if i > 1 {
		return literal("argument", fmt.Sprint(i-1))
	}
	if secretURL(s.URL) || knownKeys.MatchString(s.URL) {
		return "the url holds what looks like a literal key"
	}
	// The fields that name variables must hold names, not values.
	for _, n := range append([]string{s.BearerEnv}, values(s.EnvHeaders)...) {
		if n != "" && (!envName.MatchString(n) || knownKeys.MatchString(n) || looksRandom(n)) {
			return "a variable name field holds something else"
		}
	}
	return ""
}

func safeName(k string) string {
	if knownKeys.MatchString(k) || looksRandom(k) || !itemName.MatchString(k) {
		return "(unnamed)"
	}
	return k
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func values(m map[string]string) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		out = append(out, m[k])
	}
	return out
}

func convertServer(s codexServer) map[string]any {
	out := map[string]any{}
	if s.URL != "" {
		out["url"] = s.URL
		h := map[string]string{}
		for k, v := range s.HTTPHeaders {
			h[k] = v
		}
		for k, name := range s.EnvHeaders {
			h[k] = "${" + name + "}"
		}
		if s.BearerEnv != "" {
			h["Authorization"] = "Bearer ${" + s.BearerEnv + "}"
		}
		if len(h) > 0 {
			out["headers"] = h
		}
	} else {
		out["command"] = s.Command
		if len(s.Args) > 0 {
			out["args"] = s.Args
		}
		if len(s.Env) > 0 {
			out["env"] = s.Env
		}
		if s.Cwd != "" {
			out["cwd"] = s.Cwd
		}
	}
	// Codex's tool lists only narrow, and so do these.
	tools := map[string]bool{}
	for _, t := range s.EnabledTools {
		tools[t] = true
	}
	for _, t := range s.DisabledTools {
		if len(s.EnabledTools) == 0 {
			tools[t] = false
		} else {
			delete(tools, t)
		}
	}
	if len(s.EnabledTools) > 0 && len(tools) == 0 {
		out["disabled"] = true
	} else if len(tools) > 0 {
		out["tools"] = tools
	}
	return out
}
