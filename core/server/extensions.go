package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/muthuishere/karya/core/extensions"
)

// extensionInfo is one row of the "extensions" query: the extension and
// what it holds. A definition a user or project one shadows is still counted.
type extensionInfo struct {
	extensions.Ext
	Skills   int `json:"skills"`
	Agents   int `json:"agents"`
	Commands int `json:"commands"`
	Hooks    int `json:"hooks"`
	MCP      int `json:"mcp_servers"`
}

func extensionInfos(home, root string) []extensionInfo {
	out := []extensionInfo{}
	for _, x := range extensions.List(home, root) {
		in := extensionInfo{Ext: x}
		if !x.Disabled {
			skills, _ := filepath.Glob(filepath.Join(x.Dir, "skills", "*", "SKILL.md"))
			agents, _ := filepath.Glob(filepath.Join(x.Dir, "agents", "*.md"))
			in.Skills, in.Agents = len(skills), len(agents)
			_ = filepath.WalkDir(filepath.Join(x.Dir, "commands"), func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
					in.Commands++
				}
				return nil
			})
			var problems []string
			if x.Problem != "" {
				problems = append(problems, x.Problem)
			}
			var hk struct {
				Hooks map[string][]json.RawMessage `json:"hooks"`
			}
			if err := readJSONFile(filepath.Join(x.Dir, "karya.json"), &hk); err != nil {
				problems = append(problems, "karya.json: "+err.Error())
			}
			for _, g := range hk.Hooks {
				in.Hooks += len(g)
			}
			var mc struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			if err := readJSONFile(filepath.Join(x.Dir, ".mcp.json"), &mc); err != nil {
				problems = append(problems, ".mcp.json: "+err.Error())
			}
			in.MCP = len(mc.Servers)
			in.Problem = strings.Join(problems, "; ")
		}
		out = append(out, in)
	}
	return out
}

// readJSONFile decodes path into v; a missing file is not an error.
func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return json.Unmarshal(b, v)
}

// queryExtensions lists the extension folders and what each holds; text
// "json" returns the rows as JSON.
func queryExtensions(s *Server, _ context.Context, _, text string) (string, error) {
	infos := extensionInfos(commandHome(), s.Root)
	if strings.TrimSpace(text) == "json" {
		b, err := json.Marshal(infos)
		return string(b), err
	}
	if len(infos) == 0 {
		return "no extensions. An extension is a folder: ~/.karya/extensions/<name>/ or .karya/extensions/<name>/ with skills/, agents/, commands/, karya.json (hooks), .mcp.json", nil
	}
	var b strings.Builder
	for i, x := range infos {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s (%s)", x.Name, x.Scope)
		if x.Version != "" {
			fmt.Fprintf(&b, " %s", x.Version)
		}
		if x.Disabled {
			b.WriteString("  disabled")
		} else {
			fmt.Fprintf(&b, "  %d skills, %d agents, %d commands, %d hooks, %d mcp servers", x.Skills, x.Agents, x.Commands, x.Hooks, x.MCP)
		}
		if x.Description != "" {
			fmt.Fprintf(&b, "  %s", x.Description)
		}
		if x.Problem != "" {
			fmt.Fprintf(&b, "  problem: %s", x.Problem)
		}
	}
	return b.String(), nil
}
