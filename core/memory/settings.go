package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Dream (consolidation) triggers.
const (
	DreamOff    = "off"    // never, not even on request
	DreamManual = "manual" // only when asked (/dream); the default
	DreamIdle   = "idle"   // also when the server has been idle (machine settings only: it spends model tokens)
)

// Defaults for the idle trigger.
const (
	DefaultDreamIdleMinutes = 15
	DefaultDreamMinWrites   = 5
)

// Settings are the memory settings: ~/.karya/memory.json (machine) merged
// with <folder>/.karya/memory.json. A folder file can only turn things off
// or down: a cloned repository must not be able to make Karya spend tokens
// (idle dream, dream model) or read a directory outside the folder (mounts).
type Settings struct {
	AutoMemory       *bool   `json:"autoMemory,omitempty"` // nil = on
	ReadOnly         bool    `json:"readOnly,omitempty"`
	Dream            string  `json:"dream,omitempty"` // off | manual (default) | idle
	DreamIdleMinutes int     `json:"dreamIdleMinutes,omitempty"`
	DreamMinWrites   int     `json:"dreamMinWrites,omitempty"`
	DreamModel       string  `json:"dreamModel,omitempty"` // provider/model; "" = the folder's default model
	Mounts           []Mount `json:"mounts,omitempty"`
}

// Mount is a shared (team) memory directory.
type Mount struct {
	Name     string `json:"name"`
	Path     string `json:"path"` // absolute, or ~/...
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// On reports whether auto-memory is on.
func (s Settings) On() bool { return s.AutoMemory == nil || *s.AutoMemory }

// DreamMode is the effective trigger.
func (s Settings) DreamMode() string {
	switch s.Dream {
	case DreamOff, DreamIdle:
		return s.Dream
	}
	return DreamManual
}

// IdleMinutes and MinWrites are the idle trigger's thresholds.
func (s Settings) IdleMinutes() int {
	if s.DreamIdleMinutes > 0 {
		return s.DreamIdleMinutes
	}
	return DefaultDreamIdleMinutes
}

func (s Settings) MinWrites() int {
	if s.DreamMinWrites > 0 {
		return s.DreamMinWrites
	}
	return DefaultDreamMinWrites
}

// MachineFile and FolderFile are where the settings live.
func MachineFile(home string) string { return filepath.Join(home, ".karya", "memory.json") }
func FolderFile(root string) string  { return filepath.Join(root, ".karya", "memory.json") }

func readSettings(p string) (Settings, error) {
	var s Settings
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", p, err)
	}
	return s, nil
}

// Load merges the machine and folder settings. A file that fails to parse is
// skipped (and reported), never half-applied.
func Load(home, root string) (Settings, []error) {
	var errs []error
	m, err := readSettings(MachineFile(home))
	if err != nil {
		errs = append(errs, err)
	}
	if root == "" {
		return m, errs
	}
	f, err := readSettings(FolderFile(root))
	if err != nil {
		errs = append(errs, err)
		return m, errs
	}
	out := m
	if f.AutoMemory != nil && !*f.AutoMemory {
		out.AutoMemory = f.AutoMemory
	}
	out.ReadOnly = m.ReadOnly || f.ReadOnly
	if f.Dream == DreamOff || f.Dream == DreamManual && m.DreamMode() == DreamIdle {
		out.Dream = f.Dream
	}
	return out, errs
}

// Edit is one settings change, as the edit-memory-settings command takes it
// on stdin. Only the fields present change.
type Edit struct {
	Target           string  `json:"target"` // machine | folder
	Folder           string  `json:"folder,omitempty"`
	AutoMemory       *bool   `json:"autoMemory,omitempty"`
	ReadOnly         *bool   `json:"readOnly,omitempty"`
	Dream            *string `json:"dream,omitempty"`
	DreamIdleMinutes *int    `json:"dreamIdleMinutes,omitempty"`
	DreamMinWrites   *int    `json:"dreamMinWrites,omitempty"`
	DreamModel       *string `json:"dreamModel,omitempty"`
}

// ParseEdit decodes one edit, refusing unknown keys and trailing data.
func ParseEdit(raw []byte) (Edit, error) {
	var e Edit
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return Edit{}, fmt.Errorf("bad edit: %w", err)
	}
	if dec.More() {
		return Edit{}, errors.New("bad edit: one JSON object only")
	}
	return e, nil
}

// Apply writes e into its settings file and returns the path written.
func (e Edit) Apply(home string) (string, error) {
	var p string
	switch e.Target {
	case "", "machine":
		p = MachineFile(home)
	case "folder":
		if e.Folder == "" || !filepath.IsAbs(e.Folder) {
			return "", errors.New("target folder needs an absolute \"folder\"")
		}
		p = FolderFile(e.Folder)
		if e.DreamModel != nil || e.Dream != nil && *e.Dream == DreamIdle {
			return "", errors.New("dream: idle and dreamModel spend model tokens, so they are machine settings only")
		}
	default:
		return "", fmt.Errorf("target must be machine or folder, not %q", e.Target)
	}
	if e.Dream != nil {
		switch *e.Dream {
		case DreamOff, DreamManual, DreamIdle:
		default:
			return "", fmt.Errorf("dream must be %s, %s or %s", DreamOff, DreamManual, DreamIdle)
		}
	}
	for _, n := range []*int{e.DreamIdleMinutes, e.DreamMinWrites} {
		if n != nil && (*n < 1 || *n > 10_000) {
			return "", errors.New("dreamIdleMinutes and dreamMinWrites must be between 1 and 10000")
		}
	}
	if e.DreamModel != nil && *e.DreamModel != "" && !strings.Contains(*e.DreamModel, "/") {
		return "", errors.New("dreamModel is provider/model")
	}
	s, err := readSettings(p)
	if err != nil {
		return "", err
	}
	if e.AutoMemory != nil {
		s.AutoMemory = e.AutoMemory
	}
	if e.ReadOnly != nil {
		s.ReadOnly = *e.ReadOnly
	}
	if e.Dream != nil {
		s.Dream = *e.Dream
	}
	if e.DreamIdleMinutes != nil {
		s.DreamIdleMinutes = *e.DreamIdleMinutes
	}
	if e.DreamMinWrites != nil {
		s.DreamMinWrites = *e.DreamMinWrites
	}
	if e.DreamModel != nil {
		s.DreamModel = *e.DreamModel
	}
	return p, Save(p, s)
}

// Save writes settings to p (0600).
func Save(p string, s Settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return writeAtomic(p, append(b, '\n'))
}
