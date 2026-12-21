// Package portfile is the discovery contract between the per-folder server
// and its clients. Stdlib only (the terminal imports it).
//
// Location: <RuntimeDir>/servers/<key>.json where
//
//	RuntimeDir = $KARYA_RUNTIME_DIR, else os.UserCacheDir()/karya
//	key        = first 16 hex chars of sha256(canonical working dir)
//	canonical  = filepath.Abs + EvalSymlinks + Clean, forward slashes,
//	             lower-cased on Windows and macOS (case-insensitive FS default)
//
// The file lives outside the working dir on purpose: the folder may be shared
// or checked in; the runtime dir is per-user.
//
// Permissions: directory 0700, file 0600. On Unix, Read refuses a file that is
// group/other accessible or not owned by the current uid. On Windows the
// per-user profile ACL is relied on (no mode bits to check).
package portfile

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/osfile"
)

// Info is the port file content.
type Info struct {
	V       int       `json:"v"` // wire.Version the server speaks
	PID     int       `json:"pid"`
	Addr    string    `json:"addr"` // always 127.0.0.1:<port>
	Dir     string    `json:"dir"`  // canonical working dir
	Token   string    `json:"token,omitempty"`
	Started time.Time `json:"started"`
	// Exe is the server's binary and Built its modification time when the
	// server started: a newer binary on disk means this server is stale.
	Exe   string    `json:"exe,omitempty"`
	Built time.Time `json:"built,omitempty"`
}

// ErrNotFound means no port file exists for the directory.
var ErrNotFound = errors.New("portfile: no server registered for this directory")

// ErrInsecure means the file failed the ownership/permission check.
var ErrInsecure = errors.New("portfile: insecure port file")

// RuntimeDir returns the per-user runtime directory.
func RuntimeDir() (string, error) {
	if d := os.Getenv("KARYA_RUNTIME_DIR"); d != "" {
		return d, nil
	}
	c, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(c, "karya"), nil
}

// Canonical normalizes a working directory for keying.
func Canonical(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	abs = filepath.ToSlash(filepath.Clean(abs))
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		abs = strings.ToLower(abs)
	}
	return abs, nil
}

// Path returns the port file path for dir.
func Path(dir string) (string, error) {
	c, err := Canonical(dir)
	if err != nil {
		return "", err
	}
	rd, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(c))
	return filepath.Join(rd, "servers", hex.EncodeToString(sum[:8])+".json"), nil
}

// NewToken returns a random attach nonce (32 hex chars).
func NewToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Write atomically writes the port file for info.Dir with user-only perms.
// For the server.
func Write(info Info) (string, error) {
	p, err := Path(info.Dir)
	if err != nil {
		return "", err
	}
	if info.Dir, err = Canonical(info.Dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(info)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".port-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return p, osfile.Rename(tmp.Name(), p)
}

// Read loads and validates the port file for dir.
func Read(dir string) (Info, string, error) {
	p, err := Path(dir)
	if err != nil {
		return Info{}, "", err
	}
	return readFile(p)
}

// List returns every registered server for this user (files that fail the
// ownership or address checks are skipped). Liveness is not checked.
func List() ([]Info, error) {
	rd, err := RuntimeDir()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(rd, "servers"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, _, err := readFile(filepath.Join(rd, "servers", e.Name())); err == nil {
			out = append(out, info)
		}
	}
	return out, nil
}

func readFile(p string) (Info, string, error) {
	st, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return Info{}, p, ErrNotFound
	}
	if err != nil {
		return Info{}, p, err
	}
	if err := checkOwner(st); err != nil {
		return Info{}, p, fmt.Errorf("%w: %s: %v", ErrInsecure, p, err)
	}
	b, err := osfile.ReadFile(p)
	if err != nil {
		return Info{}, p, err
	}
	var info Info
	if err := json.Unmarshal(b, &info); err != nil {
		return Info{}, p, fmt.Errorf("portfile: %s: %w", p, err)
	}
	host, _, err := net.SplitHostPort(info.Addr)
	if err != nil || host != "127.0.0.1" {
		return Info{}, p, fmt.Errorf("%w: %s: addr %q is not 127.0.0.1", ErrInsecure, p, info.Addr)
	}
	return info, p, nil
}

// Remove deletes the port file for dir only if it still names pid
// (a newer server may have replaced it). For server shutdown and stale
// cleanup.
func Remove(dir string, pid int) error {
	info, p, err := Read(dir)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if info.PID != pid {
		return nil
	}
	return osfile.Remove(p)
}
