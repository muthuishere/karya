package ui

// Keybindings (docs/specs/session-ux.md §2): ~/.karya/keybindings.json,
//
//	[{"context": "Global"|"Chat"|"Autocomplete", "bindings": {"ctrl+k ctrl+t": "app:commandPalette", "ctrl+e": null}}]
//
// A binding maps a key, or a two-key chord, to an action; null unbinds the
// key in that context (it then reaches the input as plain typing). Problems
// in the file are warnings: the session starts with whatever was valid.
//
// Actions map onto the keys the screen already understands ("native" keys),
// so rebinding never forks the key handling: a bound key is replayed as the
// action's native key.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

// Keybinding contexts.
const (
	CtxGlobal       = "Global"
	CtxChat         = "Chat"
	CtxAutocomplete = "Autocomplete"
)

// action is one bindable action: its context and the native key the screen
// handles for it ("" = handled by the keymap itself).
type action struct {
	ctx, native, desc string
}

var actions = map[string]action{
	"app:quit":              {CtxGlobal, "ctrl+c", "detach and exit"},
	"app:commandPalette":    {CtxGlobal, "ctrl+p", "command palette"},
	"app:agents":            {CtxGlobal, "ctrl+a", "sub-agent picker"},
	"chat:externalEditor":   {CtxChat, "", "edit the input in $VISUAL / $EDITOR"},
	"chat:submit":           {CtxChat, "enter", "send"},
	"chat:cancel":           {CtxChat, "esc", "interrupt the turn"},
	"chat:cycleMode":        {CtxChat, "shift+tab", "cycle default / plan / bypass"},
	"chat:paste":            {CtxChat, "ctrl+v", "paste an image or file path"},
	"history:previous":      {CtxChat, "up", "previous prompt"},
	"history:next":          {CtxChat, "down", "next prompt"},
	"scroll:pageUp":         {CtxChat, "pgup", "scroll up"},
	"scroll:pageDown":       {CtxChat, "pgdown", "scroll down"},
	"scroll:bottom":         {CtxChat, "ctrl+end", "jump to the newest"},
	"autocomplete:accept":   {CtxAutocomplete, "tab", "complete the command"},
	"autocomplete:previous": {CtxAutocomplete, "up", "previous suggestion"},
	"autocomplete:next":     {CtxAutocomplete, "down", "next suggestion"},
}

// defaultBindings apply before the file. ctrl+e opens the external editor
// (it replaces the input's ctrl+e = line end; "end" still does that).
var defaultBindings = map[string]map[string]string{
	CtxChat: {"ctrl+e": "chat:externalEditor"},
}

// reserved keys cannot be rebound or unbound.
var reserved = map[string]string{"ctrl+c": "always quits", "ctrl+z": "suspends the terminal"}

// Keymap is the loaded bindings: context -> key (or "k1 k2" chord) -> action
// ("" = unbound).
type Keymap struct {
	b map[string]map[string]string
}

// KeybindingsPath is ~/.karya/keybindings.json.
func KeybindingsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karya", "keybindings.json")
}

// LoadKeymap reads path over the defaults. A missing file is no warning.
func LoadKeymap(path string) (*Keymap, []string) {
	km := &Keymap{b: map[string]map[string]string{}}
	for ctx, bs := range defaultBindings {
		for k, a := range bs {
			km.set(ctx, k, a)
		}
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || path == "" {
		return km, nil
	}
	if err != nil {
		return km, []string{"keybindings: " + err.Error()}
	}
	warns := km.apply(raw)
	for i := range warns {
		warns[i] = "keybindings: " + warns[i]
	}
	return km, warns
}

type bindingBlock struct {
	Context  string             `json:"context"`
	Bindings map[string]*string `json:"bindings"`
}

func (km *Keymap) apply(raw []byte) []string {
	var blocks []bindingBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return []string{"not a valid file (" + err.Error() + "); using the defaults"}
	}
	var warns []string
	for _, bl := range blocks {
		ctx := canonicalContext(bl.Context)
		if ctx == "" {
			warns = append(warns, fmt.Sprintf("unknown context %q (have Global, Chat, Autocomplete)", bl.Context))
			continue
		}
		keys := make([]string, 0, len(bl.Bindings))
		for k := range bl.Bindings {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			seq, err := ParseKeys(k)
			if err != nil {
				warns = append(warns, fmt.Sprintf("%s: %v", ctx, err))
				continue
			}
			if r, why := reservedIn(seq); r != "" { // either key of a chord: ctrl+c after ctrl+k still quits
				warns = append(warns, fmt.Sprintf("%s: %s is reserved (%s)", ctx, r, why))
				continue
			}
			a := bl.Bindings[k]
			if a == nil {
				km.set(ctx, seq, "")
				continue
			}
			act, ok := actions[*a]
			if !ok {
				warns = append(warns, fmt.Sprintf("%s: %s: unknown action %q", ctx, seq, *a))
				continue
			}
			if act.ctx != ctx && act.ctx != CtxGlobal && ctx != CtxGlobal {
				warns = append(warns, fmt.Sprintf("%s: %s: action %q belongs to %s", ctx, seq, *a, act.ctx))
				continue
			}
			km.set(ctx, seq, *a)
		}
	}
	return warns
}

// reservedIn names the first reserved key in seq, if any.
func reservedIn(seq string) (string, string) {
	for _, k := range strings.Fields(seq) {
		if why, ok := reserved[k]; ok {
			return k, why
		}
	}
	return "", ""
}

func (km *Keymap) set(ctx, seq, act string) {
	if km.b[ctx] == nil {
		km.b[ctx] = map[string]string{}
	}
	km.b[ctx][seq] = act
}

func canonicalContext(s string) string {
	for _, c := range []string{CtxGlobal, CtxChat, CtxAutocomplete} {
		if strings.EqualFold(s, c) {
			return c
		}
	}
	return ""
}

// lookup finds seq in the contexts, most specific first.
func (km *Keymap) lookup(ctxs []string, seq string) (act string, found bool) {
	for _, c := range ctxs {
		if a, ok := km.b[c][seq]; ok {
			return a, true
		}
	}
	return "", false
}

// isPrefix: some chord in ctxs starts with key.
func (km *Keymap) isPrefix(ctxs []string, key string) bool {
	for _, c := range ctxs {
		for seq := range km.b[c] {
			if first, _, ok := strings.Cut(seq, " "); ok && first == key {
				return true
			}
		}
	}
	return false
}

// Lines renders the effective bindings, for /keybindings.
func (km *Keymap) Lines() []string {
	var out []string
	for _, c := range []string{CtxGlobal, CtxChat, CtxAutocomplete} {
		seqs := make([]string, 0, len(km.b[c]))
		for s := range km.b[c] {
			seqs = append(seqs, s)
		}
		sort.Strings(seqs)
		for _, s := range seqs {
			a := km.b[c][s]
			if a == "" {
				a = "(unbound)"
			}
			out = append(out, fmt.Sprintf("%-13s %-16s %s", c, s, a))
		}
	}
	return out
}

// keyAliases are accepted spellings, mapped to the screen's names.
var keyAliases = map[string]string{
	"escape": "esc", "return": "enter", "del": "delete", "spacebar": "space",
	"pageup": "pgup", "pagedown": "pgdown", "arrowup": "up", "arrowdown": "down",
	"arrowleft": "left", "arrowright": "right", "bs": "backspace", "ins": "insert",
}

var modAliases = map[string]string{
	"ctrl": "ctrl", "control": "ctrl", "alt": "alt", "opt": "alt", "option": "alt",
	"shift": "shift", "meta": "meta", "super": "super", "cmd": "super", "command": "super", "win": "super",
}

var modOrder = []string{"ctrl", "alt", "shift", "meta", "hyper", "super"}

var namedKeys = map[string]rune{
	"enter": tea.KeyEnter, "tab": tea.KeyTab, "backspace": tea.KeyBackspace, "esc": tea.KeyEscape,
	"space": tea.KeySpace, "up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"insert": tea.KeyInsert, "delete": tea.KeyDelete, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown,
	"home": tea.KeyHome, "end": tea.KeyEnd,
	"f1": tea.KeyF1, "f2": tea.KeyF2, "f3": tea.KeyF3, "f4": tea.KeyF4, "f5": tea.KeyF5, "f6": tea.KeyF6,
	"f7": tea.KeyF7, "f8": tea.KeyF8, "f9": tea.KeyF9, "f10": tea.KeyF10, "f11": tea.KeyF11, "f12": tea.KeyF12,
}

// ParseKeys normalises "Ctrl+K  cmd+t" to the screen's keystroke names
// ("ctrl+k super+t"): modifiers in a fixed order, aliases resolved. At most
// two keys (a chord).
func ParseKeys(s string) (string, error) {
	parts := strings.Fields(s)
	if len(parts) == 0 {
		return "", errors.New("empty key")
	}
	if len(parts) > 2 {
		return "", fmt.Errorf("%q: chords are two keys at most", s)
	}
	for i, p := range parts {
		k, err := parseKey(p)
		if err != nil {
			return "", err
		}
		parts[i] = k
	}
	return strings.Join(parts, " "), nil
}

func parseKey(s string) (string, error) {
	toks := strings.Split(strings.ToLower(s), "+")
	if strings.HasSuffix(s, "++") || s == "+" { // "ctrl++": the plus key
		toks = append(toks[:len(toks)-2], "+")
	}
	base := toks[len(toks)-1]
	mods := map[string]bool{}
	for _, m := range toks[:len(toks)-1] {
		c, ok := modAliases[m]
		if !ok {
			return "", fmt.Errorf("%q: unknown modifier %q", s, m)
		}
		mods[c] = true
	}
	if a, ok := keyAliases[base]; ok {
		base = a
	}
	if _, ok := namedKeys[base]; !ok && utf8.RuneCountInString(base) != 1 {
		return "", fmt.Errorf("%q: unknown key %q", s, base)
	}
	var b strings.Builder
	for _, m := range modOrder {
		if mods[m] {
			b.WriteString(m + "+")
		}
	}
	b.WriteString(base)
	return b.String(), nil
}

// keyMsg builds the key press whose String() is the keystroke ks (used to
// replay an action's native key).
func keyMsg(ks string) tea.KeyPressMsg {
	toks := strings.Split(ks, "+")
	base := toks[len(toks)-1]
	if strings.HasSuffix(ks, "++") {
		base = "+"
		toks = toks[:len(toks)-1]
	}
	var k tea.Key
	for _, m := range toks[:len(toks)-1] {
		switch m {
		case "ctrl":
			k.Mod |= tea.ModCtrl
		case "alt":
			k.Mod |= tea.ModAlt
		case "shift":
			k.Mod |= tea.ModShift
		case "meta":
			k.Mod |= tea.ModMeta
		case "hyper":
			k.Mod |= tea.ModHyper
		case "super":
			k.Mod |= tea.ModSuper
		}
	}
	if r, ok := namedKeys[base]; ok {
		k.Code = r
	} else {
		r, _ := utf8.DecodeRuneInString(base)
		k.Code = r
		if k.Mod == 0 {
			k.Text = base
		}
	}
	return tea.KeyPressMsg(k)
}
