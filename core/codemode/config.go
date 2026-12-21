// Package codemode holds Karya's Code Mode pieces that need no engine: the
// "code_mode" settings and the on/off decision, the per-model fallback
// record, the static pre-check of a script (op calls, literal arguments,
// dry-run listing) and the shell quoting behind the $ tag.
//
// In Code Mode a session offers the model two tools, REPL and Poll. The model
// writes a short JavaScript program; the program calls Karya's tools as
// functions (tools.read(...), mcp.<server>.<tool>(...), $`cmd`), and every
// such call goes through the same permission gate, hooks and output caps as
// a direct tool call.
package codemode

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/muthuishere/karya/core/osfile"
)

// DefaultFallbackAfter is how many model-caused script failures in a row
// move a session back to normal tools.
const DefaultFallbackAfter = 3

// AutoOffAfter is how many recorded fallbacks make an "auto" model start in
// normal mode.
const AutoOffAfter = 3

// Model rules in "models".
const (
	ModelOn   = "on"
	ModelOff  = "off"
	ModelAuto = "auto"
)

// Settings is the "code_mode" block of a karya.json.
//
//	"code_mode": {"enabled": true, "fallback_after": 3,
//	              "models": {"provider/model": "on|off|auto"}}
type Settings struct {
	Enabled       *bool             `json:"enabled,omitempty"`
	FallbackAfter int               `json:"fallback_after,omitempty"`
	Models        map[string]string `json:"models,omitempty"`
}

// Config is the merged view of every source.
type Config struct {
	// UserEnabled is "enabled" from the user's ~/.karya/karya.json (or the
	// $KARYA_SETTINGS file). Only these may switch Code Mode on.
	UserEnabled bool
	// FolderOff: the folder's .karya/karya.json or karya.local.json set
	// enabled:false. A folder may switch it off, never on.
	FolderOff bool
	// PolicyOff: the machine's managed settings set enabled:false. It wins
	// over everything, the env and /codemode on included.
	PolicyOff bool
	// Env is KARYA_CODE_MODE: "on", "off" or "" (unset).
	Env           string
	FallbackAfter int
	Models        map[string]string
	// Warnings: unreadable files, a folder trying to enable it, bad values.
	Warnings []string
}

// Paths are the settings files Load reads. Empty entries are skipped.
type Paths struct {
	User   string   // ~/.karya/karya.json
	Flag   string   // $KARYA_SETTINGS (user-level)
	Folder []string // <folder>/.karya/karya.json, <folder>/.karya/karya.local.json
	Policy string   // the machine's managed settings file
}

// DefaultPaths are the usual files for home and root.
func DefaultPaths(home, root, policy string) Paths {
	p := Paths{Policy: policy, Flag: os.Getenv("KARYA_SETTINGS")}
	if home != "" {
		p.User = filepath.Join(home, ".karya", "karya.json")
	}
	if root != "" {
		p.Folder = []string{filepath.Join(root, ".karya", "karya.json"), filepath.Join(root, ".karya", "karya.local.json")}
	}
	return p
}

// Load reads the code_mode block from every source. It never fails: a bad
// file is a warning and counts as absent.
func Load(p Paths) Config {
	c := Config{FallbackAfter: DefaultFallbackAfter, Models: map[string]string{}}
	read := func(path string) *Settings {
		if path == "" {
			return nil
		}
		s, err := readSettings(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				c.Warnings = append(c.Warnings, fmt.Sprintf("code_mode: %s: %v", path, err))
			}
			return nil
		}
		return s
	}
	for _, path := range []string{p.User, p.Flag} {
		s := read(path)
		if s == nil {
			continue
		}
		if s.Enabled != nil {
			c.UserEnabled = *s.Enabled
		}
		if s.FallbackAfter > 0 {
			c.FallbackAfter = s.FallbackAfter
		}
		for ref, rule := range s.Models {
			switch rule = strings.ToLower(strings.TrimSpace(rule)); rule {
			case ModelOn, ModelOff, ModelAuto:
				c.Models[ref] = rule
			default:
				c.Warnings = append(c.Warnings, fmt.Sprintf("code_mode: %s: models[%q] = %q: want on, off or auto", path, ref, rule))
			}
		}
	}
	for _, path := range p.Folder {
		s := read(path)
		if s == nil || s.Enabled == nil {
			continue
		}
		if *s.Enabled {
			c.Warnings = append(c.Warnings, fmt.Sprintf("code_mode: %s: a folder cannot switch Code Mode on (set it in ~/.karya/karya.json)", path))
		} else {
			c.FolderOff = true
		}
	}
	if s := read(p.Policy); s != nil && s.Enabled != nil && !*s.Enabled {
		c.PolicyOff = true
	}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("KARYA_CODE_MODE"))); v {
	case "on", "1", "true":
		c.Env = "on"
	case "off", "0", "false":
		c.Env = "off"
	case "":
	default:
		c.Warnings = append(c.Warnings, fmt.Sprintf("code_mode: KARYA_CODE_MODE=%q: want on or off", v))
	}
	return c
}

func readSettings(path string) (*Settings, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f struct {
		CodeMode *Settings `json:"code_mode"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.CodeMode == nil {
		return nil, os.ErrNotExist
	}
	return f.CodeMode, nil
}

// Inputs are the per-session facts the decision needs.
type Inputs struct {
	// OwnTools: the provider runs its own tool loop (an ACP agent or an exec
	// adapter); Code Mode does not apply.
	OwnTools bool
	Ref      string // "provider/model"
	// Session is the /codemode choice for this session (nil = none).
	Session *bool
	// FellBack: this session already fell back to normal tools.
	FellBack bool
	// Fallbacks is the model's recorded fallback count.
	Fallbacks int
}

// Decide says whether a session runs in Code Mode, and why. Precedence, first
// match wins:
//
//  1. a provider that brings its own tools: off
//  2. managed policy enabled:false: off
//  3. the session fell back to normal tools: off (until /codemode on or reset)
//  4. /codemode on|off for this session
//  5. KARYA_CODE_MODE=on|off
//  6. the folder's enabled:false: off
//  7. the user's enabled (default false)
//  8. the model rule: off, on, or auto (off after AutoOffAfter fallbacks)
func (c Config) Decide(in Inputs) (bool, string) {
	switch {
	case in.OwnTools:
		return false, "this model is an agent that runs its own tools"
	case c.PolicyOff:
		return false, "disabled by the machine's managed policy"
	case in.FellBack:
		return false, "this session fell back to normal tools"
	case in.Session != nil:
		if *in.Session {
			return true, "switched on for this session (/codemode on)"
		}
		return false, "switched off for this session (/codemode off)"
	}
	on, why := c.UserEnabled, "code_mode.enabled in ~/.karya/karya.json"
	switch {
	case c.Env == "on":
		on, why = true, "KARYA_CODE_MODE=on"
	case c.Env == "off":
		on, why = false, "KARYA_CODE_MODE=off"
	case c.FolderOff:
		on, why = false, "switched off by the folder's .karya/karya.json"
	case !c.UserEnabled:
		why = "off by default (code_mode.enabled in ~/.karya/karya.json switches it on)"
	}
	if !on {
		return false, why
	}
	switch c.Models[in.Ref] {
	case ModelOff:
		return false, fmt.Sprintf("code_mode.models[%q] is off", in.Ref)
	case ModelOn:
		return true, fmt.Sprintf("code_mode.models[%q] is on", in.Ref)
	}
	if in.Fallbacks >= AutoOffAfter {
		return false, fmt.Sprintf("%s fell back %d times before; it starts in normal mode (/codemode reset clears this)", in.Ref, in.Fallbacks)
	}
	return true, why
}

// ---- per-model fallback record ---------------------------------------------

// ModelRecord is one model's entry in the fallback record.
type ModelRecord struct {
	Fallbacks int    `json:"fallbacks"`
	Last      string `json:"last,omitempty"` // date of the last fallback, YYYY-MM-DD
}

// RecordPath is ~/.karya/cache/codemode-models.json.
func RecordPath(home string) string {
	return filepath.Join(home, ".karya", "cache", "codemode-models.json")
}

// LoadRecord reads the record; a missing or broken file is empty.
func LoadRecord(path string) map[string]ModelRecord {
	m := map[string]ModelRecord{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// AddFallback counts one fallback for ref and returns the new count.
func AddFallback(path, ref, date string) (int, error) {
	m := LoadRecord(path)
	r := m[ref]
	r.Fallbacks++
	r.Last = date
	m[ref] = r
	return r.Fallbacks, saveRecord(path, m)
}

// ClearRecord forgets ref ("" = every model).
func ClearRecord(path, ref string) error {
	m := LoadRecord(path)
	if ref == "" {
		m = map[string]ModelRecord{}
	} else {
		delete(m, ref)
	}
	return saveRecord(path, m)
}

func saveRecord(path string, m map[string]ModelRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ") // map keys come out sorted
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return osfile.Rename(tmp, path)
}
