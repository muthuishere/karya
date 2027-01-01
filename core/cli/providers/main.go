// Command karya providers: check a provider from the terminal.
//
//	karya providers test <id|id/model> [--json]
//
// test lists the provider's models, sends one chat completion with
// max_tokens 1 through the same client settings a session uses (base URL,
// style, headers, key), and prints the status, the latency and the model's
// window. Exit 0 ok, 1 failed, 2 usage (or not an http provider).
package providers

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/server"
)

const usage = "usage: karya providers test <id|id/model> [--json]"

// Result is what test reports; --json prints it as one object.
type Result struct {
	OK        bool   `json:"ok"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Status    string `json:"status"` // ok | failed
	Models    int    `json:"models"` // models listed; -1 = the list failed
	Window    int    `json:"window"` // tokens; 0 = unknown
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// Main runs karya providers.
func Main(args []string) int { return run(args, os.Stdout, os.Stderr) }

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 || args[0] != "test" {
		fmt.Fprintln(errw, usage)
		return 2
	}
	fs := flag.NewFlagSet("karya providers test", flag.ContinueOnError)
	fs.SetOutput(errw)
	asJSON := fs.Bool("json", false, "print one JSON object")
	rest := args[1:]
	var id string
	if len(rest) > 0 && len(rest[0]) > 0 && rest[0][0] != '-' {
		id, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil || id == "" || fs.NArg() > 0 {
		fmt.Fprintln(errw, usage)
		return 2
	}
	// fail reports an error that stops the test before it runs: with --json
	// as one object on stdout, so a script always gets JSON.
	fail := func(code int, msg string) int {
		if *asJSON {
			b, _ := json.Marshal(map[string]any{"ok": false, "provider": id, "error": msg})
			fmt.Fprintln(out, string(b))
		} else {
			fmt.Fprintln(errw, "karya providers:", msg)
		}
		return code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(1, err.Error())
	}
	wd, _ := os.Getwd()
	reg, err := providers.Load(home, wd)
	if err != nil {
		return fail(1, err.Error())
	}
	res, err := reg.Resolve(id)
	if err != nil {
		return fail(1, err.Error())
	}
	if res.P.Kind != providers.KindHTTP {
		return fail(2, res.P.ID+": not an http provider")
	}
	r := test(context.Background(), reg, res, filepath.Join(home, ".karya", "cache"))
	r.OK = r.Status == "ok"
	if *asJSON {
		b, _ := json.Marshal(r)
		fmt.Fprintln(out, string(b))
	} else {
		fmt.Fprintf(out, "provider: %s/%s\n", r.Provider, r.Model)
		if r.Models >= 0 {
			fmt.Fprintf(out, "models: %d\n", r.Models)
		} else {
			fmt.Fprintln(out, "models: list failed")
		}
		fmt.Fprintf(out, "window: %d\nstatus: %s\nlatency_ms: %d\n", r.Window, r.Status, r.LatencyMS)
		if r.Error != "" {
			fmt.Fprintf(out, "error: %s\n", r.Error)
		}
	}
	if r.Status != "ok" {
		return 1
	}
	return 0
}

func keyFunc(ref string) (string, error) {
	k, err := keys.Resolve(ref)
	if err != nil {
		return "", err
	}
	if k.Value != "" {
		return k.Value, nil
	}
	return os.Getenv(k.Env), nil
}

func test(ctx context.Context, reg *providers.Registry, res providers.Resolved, cacheDir string) Result {
	p := res.P
	r := Result{Provider: p.ID, Model: res.Model, Status: "failed", Window: res.Context}
	fail := func(err error) Result {
		r.Error = server.ExplainProviderErr(err, p.ID+"/"+res.Model, p.Key)
		return r
	}
	base, err := p.ResolvedBaseURL(keyFunc)
	if err != nil {
		return fail(err)
	}
	var keyEnv, keyVal string
	if !p.NoKey && p.Key != "" {
		k, err := keys.Resolve(p.Key)
		if err != nil {
			return fail(fmt.Errorf("%s key %s: %w", p.ID, p.Key, err))
		}
		keyEnv, keyVal = k.Env, k.Value
		if keyEnv != "" && os.Getenv(keyEnv) == "" {
			return fail(fmt.Errorf("%s: $%s is not set (karya connect %s)", p.ID, keyEnv, p.ID))
		}
	}
	if p.NoKey {
		keyVal = "no-key" // not a secret: a local server ignores it, and toolnexus needs some value (as in a session)
	}
	var headers map[string]string
	if len(p.Headers) > 0 {
		if headers, err = p.ResolveHeaders(keyFunc); err != nil {
			return fail(err)
		}
	}

	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	ms, lerr := reg.Models(lctx, p, keyFunc, cacheDir, true)
	cancel()
	r.Models = len(ms)
	if lerr != nil && len(ms) == 0 {
		r.Models = -1
	}
	for _, m := range ms {
		if m.ID == res.Model && m.Context > 0 {
			r.Window = m.Context
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tk, err := tn.CreateToolkit(cctx, tn.Options{})
	if err != nil {
		return fail(err)
	}
	c := tn.CreateClient(tn.ClientOptions{
		BaseURL:   base,
		Style:     tn.ClientStyle(p.Style),
		Model:     res.Model,
		APIKeyEnv: keyEnv,
		APIKey:    keyVal,
		Headers:   headers,
		MaxTurns:  1,
		Retries:   1,
		BodyTransform: func(b map[string]any) map[string]any {
			b["max_tokens"] = 1
			return b
		},
	})
	start := time.Now()
	_, err = c.Run(cctx, "ping", tk)
	r.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		var pe *tn.ProviderError
		if !errors.As(err, &pe) && lerr != nil && r.Models < 0 {
			err = fmt.Errorf("%w (models list: %v)", err, lerr)
		}
		return fail(err)
	}
	r.Status = "ok"
	return r
}
