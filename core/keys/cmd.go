package keys

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/shell"
)

// IsCommandRef says whether ref is "${<command>}": a shell command whose
// stdout is the value, e.g. ${sec get API_KEY} or ${op read op://x/y}. A
// ${NAME} with no whitespace is a name lookup, not a command.
func IsCommandRef(ref string) bool {
	inner, ok := commandOf(ref)
	return ok && strings.ContainsAny(inner, " \t")
}

func commandOf(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "${") && strings.HasSuffix(ref, "}") {
		return strings.TrimSpace(ref[2 : len(ref)-1]), true
	}
	return "", false
}

// CommandTTL is how long a command's output is reused. Tokens from commands
// like `gcloud auth print-access-token` last an hour, so a value older than
// this is fetched again; the server also rebuilds a session's client when
// its key came from a command and is this old.
var CommandTTL = 40 * time.Minute

func init() { // KARYA_KEY_TTL=10m tunes it (e.g. for a command that prompts)
	if d, err := time.ParseDuration(os.Getenv("KARYA_KEY_TTL")); err == nil && d > 0 {
		CommandTTL = d
	}
}

type cmdEntry struct {
	v  string
	at time.Time
}

var (
	cmdMu    sync.Mutex
	cmdCache = map[string]cmdEntry{}
	now      = time.Now
)

// HasCommand says whether s holds a ${command} (a ${...} with whitespace),
// whole or inside text like "Bearer ${gcloud auth print-access-token}".
func HasCommand(s string) bool {
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			return false
		}
		j := strings.Index(s[i:], "}")
		if j < 0 {
			return false
		}
		if strings.ContainsAny(s[i+2:i+j], " \t") {
			return true
		}
		s = s[i+j+1:]
	}
}

// runCommandRef runs the command and reuses its output for CommandTTL
// (commands like `sec get` may prompt or cost). stderr is dropped and never
// reported: it could echo the value.
func runCommandRef(ref string) (string, error) {
	inner, _ := commandOf(ref)
	cmdMu.Lock()
	defer cmdMu.Unlock()
	if e, ok := cmdCache[inner]; ok && now().Sub(e.at) < CommandTTL {
		return e.v, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := shell.Command(ctx, inner)
	if runtime.GOOS == "windows" {
		if sh, err := exec.LookPath("sh"); err == nil { // references written for Git's sh keep working
			c = exec.CommandContext(ctx, sh, "-c", inner)
		}
	}
	var out bytes.Buffer
	c.Stdout = &out
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("${%s}: %v", inner, err)
	}
	v := strings.TrimSpace(out.String())
	if v == "" {
		return "", fmt.Errorf("${%s}: printed nothing", inner)
	}
	cmdCache[inner] = cmdEntry{v, now()}
	return v, nil
}
