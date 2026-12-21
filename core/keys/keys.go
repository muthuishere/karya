// Package keys resolves a provider key reference to something the engine
// can use, without the value ever reaching a prompt, a log or the wire:
//
//	sec:NAME  the value from the user's sec vault (read in-process, audited as "karya")
//	env:NAME  the environment variable NAME (the engine reads it)
//	NAME      same as env:NAME
//	${cmd args}       the stdout of a shell command (op read …, pass show …, gh auth token)
//	${sec:NAME}       braces around any reference above are allowed
//	dotenv:NAME       NAME from ~/.config/karya/.env or ~/.karya/.env
//	dotenv:PATH#NAME  NAME from the .env file at PATH (~ allowed)
//
// A bare or env: NAME falls back to the vault, then to those two .env files,
// when the environment does not have it.
package keys

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/muthuishere/secure-agent/pkg/vault"
)

// Key is a resolved reference: either an env var name or an in-memory value.
type Key struct {
	Env   string // engine reads the key from this variable
	Value string // the key itself (sec); never print
	Ref   string // what the user wrote, safe to show
}

var (
	aliasMu sync.RWMutex
	aliases map[string]string
)

// SetAliases installs providers.yaml's "secrets:" map: a NAME (bare or
// env:NAME) resolves through its alias target instead, e.g.
// ANTHROPIC_API_KEY -> sec:CLAUDE_200_API_KEY.
func SetAliases(m map[string]string) {
	aliasMu.Lock()
	aliases = m
	aliasMu.Unlock()
}

func aliasOf(name string) (string, bool) {
	aliasMu.RLock()
	defer aliasMu.RUnlock()
	t, ok := aliases[name]
	return t, ok
}

var (
	once sync.Once
	v    *vault.Vault
	verr error
)

func openVault() (*vault.Vault, error) {
	once.Do(func() { v, verr = vault.OpenAs("karya") })
	return v, verr
}

// Resolve turns a reference into a Key. An empty ref is an empty Key (the
// engine then uses its defaults for the known provider hosts).
func Resolve(ref string) (Key, error) { return resolve(ref, true) }

func resolve(ref string, useAlias bool) (Key, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Key{}, nil
	}
	if IsCommandRef(ref) {
		v, err := runCommandRef(ref)
		if err != nil {
			return Key{}, err
		}
		return Key{Value: v, Ref: ref}, nil
	}
	if inner, ok := commandOf(ref); ok {
		// ${sec:NAME} / ${NAME} / ${dotenv:NAME}: braces around a plain reference.
		k, err := resolve(inner, useAlias)
		if err == nil {
			k.Ref = ref
		}
		return k, err
	}
	if useAlias && !strings.HasPrefix(ref, "sec:") && !strings.HasPrefix(ref, "dotenv:") {
		if t, ok := aliasOf(strings.TrimPrefix(ref, "env:")); ok {
			k, err := resolve(t, false)
			if err == nil {
				k.Ref = ref
			}
			return k, err
		}
	}
	if name, ok := strings.CutPrefix(ref, "sec:"); ok {
		vt, err := openVault()
		if err != nil {
			return Key{}, fmt.Errorf("sec vault: %w", err)
		}
		val, err := vt.Get(name)
		if err != nil {
			return Key{}, fmt.Errorf("sec:%s: %w", name, err)
		}
		if val == "" {
			return Key{}, fmt.Errorf("sec:%s is empty", name)
		}
		return Key{Value: val, Ref: ref}, nil
	}
	if rest, ok := strings.CutPrefix(ref, "dotenv:"); ok {
		file, name := "", rest
		if i := strings.LastIndex(rest, "#"); i >= 0 {
			file, name = rest[:i], rest[i+1:]
		}
		val, ok := dotenvLookup(file, name)
		if !ok || val == "" {
			return Key{}, fmt.Errorf("dotenv:%s not found", rest)
		}
		return Key{Value: val, Ref: ref}, nil
	}
	name := strings.TrimPrefix(ref, "env:")
	if name == "" {
		return Key{}, errors.New("empty key reference")
	}
	if os.Getenv(name) == "" && hasVault(name) { // the vault itself: Has also says yes for a .env entry
		// Not in the environment but in the vault under the same name: use
		// it, so a key kept only in sec works with no config.
		return Resolve("sec:" + name)
	}
	if os.Getenv(name) == "" {
		if val, ok := dotenvLookup("", name); ok && val != "" {
			return Key{Value: val, Ref: ref}, nil
		}
	}
	return Key{Env: name, Ref: ref}, nil
}

// Has says whether the vault holds name. It reads names only, never a
// value; no vault (or KARYA_NO_SEC=1) is "no".
func Has(name string) bool {
	if t, ok := aliasOf(name); ok {
		switch {
		case IsCommandRef(t):
			return true // would need to run it; assume it works, errors surface at use
		case strings.HasPrefix(t, "sec:"):
			return hasVault(strings.TrimPrefix(t, "sec:"))
		case strings.HasPrefix(t, "dotenv:"):
			rest := strings.TrimPrefix(t, "dotenv:")
			file, n := "", rest
			if i := strings.LastIndex(rest, "#"); i >= 0 {
				file, n = rest[:i], rest[i+1:]
			}
			v, ok := dotenvLookup(file, n)
			return ok && v != ""
		default:
			return os.Getenv(strings.TrimPrefix(t, "env:")) != ""
		}
	}
	return hasVault(name) || func() bool { v, ok := dotenvLookup("", name); return ok && v != "" }()
}

func hasVault(name string) bool {
	if os.Getenv("KARYA_NO_SEC") == "1" {
		return false
	}
	vt, err := openVault()
	if err != nil {
		return false
	}
	return vt.Has(name)
}

// Present says whether ref would give a key, without reading a vault value or
// running a command. known is false for a ${command}: only running it tells.
func Present(ref string) (present, known bool) {
	ref = strings.TrimSpace(ref)
	if IsCommandRef(ref) {
		return false, false
	}
	if inner, ok := commandOf(ref); ok {
		return Present(inner)
	}
	if name, ok := strings.CutPrefix(ref, "sec:"); ok {
		return hasVault(name), true
	}
	if rest, ok := strings.CutPrefix(ref, "dotenv:"); ok {
		file, name := "", rest
		if i := strings.LastIndex(rest, "#"); i >= 0 {
			file, name = rest[:i], rest[i+1:]
		}
		v, ok := dotenvLookup(file, name)
		return ok && v != "", true
	}
	name := strings.TrimPrefix(ref, "env:")
	if t, ok := aliasOf(name); ok && IsCommandRef(t) {
		return false, false
	}
	return name != "" && (os.Getenv(name) != "" || Has(name)), true
}

// Store saves a key in the sec vault under name (for /connect). The value
// is never echoed.
func Store(name, value string) error {
	if err := vault.ValidName(name); err != nil {
		return err
	}
	vt, err := openVault()
	if err != nil {
		return fmt.Errorf("sec vault: %w", err)
	}
	return vt.Set(name, value)
}

// Redact removes every given secret value (and its base64/hex/url forms)
// from b. names label the secrets in the replacement marker.
func Redact(b []byte, secrets map[string]string) []byte {
	if len(secrets) == 0 {
		return b
	}
	// The vault's redactor knows lowercase hex only; `xxd -u`, `od` and many
	// dumps print it upper case.
	all := make(map[string]string, 2*len(secrets))
	for name, v := range secrets {
		all[name] = v
		if len(v) >= 6 {
			all[name+"_HEX"] = strings.ToUpper(hex.EncodeToString([]byte(v)))
		}
	}
	return vault.Redact(b, all)
}
