package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/proctree"
)

// Order is how providers are listed and which one is the default when no
// config names a model: the first one that is ready.
var Order = []string{"claude", "openrouter", "codex", "grok", "devin", "opencode", "agy", "anthropic", "openai", "google", "deepseek", "xai", "groq", "mistral", "ollama", "lmstudio"}

// Ordered is r.IDs() with Order first, the rest alphabetical.
func (r *Registry) Ordered() []string {
	ids := r.IDs()
	rank := func(id string) int {
		for i, o := range Order {
			if o == id {
				return i
			}
		}
		return len(Order)
	}
	sort.SliceStable(ids, func(i, j int) bool { return rank(ids[i]) < rank(ids[j]) })
	return ids
}

// AutoModel is the first ready provider in Ordered, as "provider/model", or
// "" when nothing on this machine can run.
func (r *Registry) AutoModel() string {
	for _, id := range r.Ordered() {
		p := r.P[id]
		if ok, _ := r.Ready(p); !ok {
			continue
		}
		m := p.Default
		if m == "" {
			for mid := range p.Models {
				m = mid
				break
			}
		}
		if m == "" {
			continue // an HTTP provider with no default needs the user to pick
		}
		return id + "/" + m
	}
	return ""
}

// Listed is one model from a provider's live list, joined with config metadata.
type Listed struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"` // the agent's own name for it, when it differs from ID
	Context int    `json:"context,omitempty"`
}

// KeyFunc turns a key reference into its value at the point of use. It is
// the caller's (core/keys); this package never sees the vault.
type KeyFunc func(ref string) (string, error)

// CacheTTL is how long a live list counts as new. An older one is still
// shown at once, and is asked for again in the background.
const CacheTTL = 24 * time.Hour

// runsCommand: the key reference is a command, like ${gcloud auth print-access-token}.
func runsCommand(ref string) bool {
	return strings.HasPrefix(ref, "${") && strings.ContainsAny(ref, " \t")
}

// failTTL is how long an agent that failed, or listed nothing, is left
// alone: starting it takes seconds, and /models asks every provider.
const failTTL = 10 * time.Minute

type failure struct {
	at  time.Time
	err error // nil: it answered, with no models
}

var (
	listMu     sync.Mutex
	failed     = map[string]failure{} // by cache file
	refreshing = map[string]bool{}    // a background fetch is running
)

// cachedList answers from cacheDir when it can, else from fetch, whose list
// it keeps. from names what gave the list: a list from another command is
// not used. starts: fetch starts a program, so a failure is remembered too.
func cachedList(ctx context.Context, cacheDir, id, from string, refresh, starts bool, fetch func(context.Context) ([]Listed, error)) ([]Listed, error) {
	if cacheDir == "" {
		return fetch(ctx)
	}
	cp := cachePath(cacheDir, id)
	get := func(ctx context.Context) ([]Listed, error) {
		out, err := fetch(ctx)
		listMu.Lock()
		delete(failed, cp)
		if starts && len(out) == 0 && ctx.Err() == nil {
			failed[cp] = failure{time.Now(), err}
		}
		listMu.Unlock()
		if err == nil && len(out) > 0 {
			if b, err := json.Marshal(cached{At: time.Now(), Models: out, From: from}); err == nil {
				os.MkdirAll(filepath.Dir(cp), 0o700)
				os.WriteFile(cp, b, 0o600)
			}
		}
		return out, err
	}
	var c cached
	b, err := os.ReadFile(cp)
	have := err == nil && json.Unmarshal(b, &c) == nil && c.From == from && len(c.Models) > 0
	if refresh {
		out, err := get(ctx)
		if err != nil && have {
			return c.Models, err
		}
		return out, err
	}
	if have && time.Since(c.At) < CacheTTL {
		return c.Models, nil
	}
	listMu.Lock()
	f, bad := failed[cp]
	bad = bad && time.Since(f.at) < failTTL
	start := have && !bad && !refreshing[cp]
	if start {
		refreshing[cp] = true
	}
	listMu.Unlock()
	if start {
		go func() {
			defer func() {
				listMu.Lock()
				delete(refreshing, cp)
				listMu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
			defer cancel()
			_, _ = get(ctx)
		}()
	}
	if have {
		return c.Models, nil
	}
	if bad {
		return nil, f.err
	}
	return get(ctx)
}

type cached struct {
	At     time.Time `json:"at"`
	Models []Listed  `json:"models"`
	From   string    `json:"from,omitempty"` // the ACP command that gave the list
}

func cachePath(cacheDir, id string) string { return filepath.Join(cacheDir, "models", id+".json") }

// CachedContext is model's context window from provider id's cached live
// list (0 = not listed, or the list gave none). The TTL is ignored: an old
// list still states a model's window correctly.
func CachedContext(cacheDir, id, model string) int {
	if cacheDir == "" {
		return 0
	}
	b, err := os.ReadFile(cachePath(cacheDir, id))
	if err != nil {
		return 0
	}
	var c cached
	if json.Unmarshal(b, &c) != nil {
		return 0
	}
	for _, m := range c.Models {
		if m.ID == model {
			return m.Context
		}
	}
	return 0
}

// Models lists p's models: config models, plus the live list for HTTP
// providers (kept in cacheDir, see cachedList; refresh asks now). ACP agents
// report their models when a session opens, so Karya opens one (acpLive).
func (r *Registry) Models(ctx context.Context, p *Provider, key KeyFunc, cacheDir string, refresh bool) ([]Listed, error) {
	seen := map[string]Listed{}
	for id, m := range p.Models {
		seen[id] = Listed{ID: id, Context: m.Context}
	}
	if p.Default != "" {
		if _, ok := seen[p.Default]; !ok {
			seen[p.Default] = Listed{ID: p.Default}
		}
	}
	var liveErr error
	order := map[string]int{} // an agent lists its best models first
	if p.Kind == KindHTTP || p.Kind == KindACP || (p.Kind == KindExec && len(p.ModelsCmd) > 0) {
		var live []Listed
		var err error
		if p.Kind == KindHTTP {
			live, err = cachedList(ctx, cacheDir, p.ID, "", refresh, runsCommand(p.Key), func(ctx context.Context) ([]Listed, error) { return r.live(ctx, p, key) })
		} else if p.Kind == KindExec {
			live, err = cachedList(ctx, cacheDir, p.ID, "", refresh, true, func(ctx context.Context) ([]Listed, error) { return execLive(ctx, p) })
		} else {
			var argv []string
			if argv, err = r.Argv(p); err == nil {
				live, err = cachedList(ctx, cacheDir, p.ID, strings.Join(argv, " "), refresh, true, func(ctx context.Context) ([]Listed, error) { return acpLive(ctx, p, argv) })
			}
		}
		liveErr = err
		for i, l := range live {
			if p.Kind == KindACP {
				order[l.ID] = i + 1
			}
			if m, ok := seen[l.ID]; ok && m.Context > 0 {
				l.Context = m.Context // config wins
			}
			seen[l.ID] = l
		}
	}
	out := make([]Listed, 0, len(seen))
	for _, l := range seen {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := order[out[i].ID], order[out[j].ID]; a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	if len(out) == 0 && liveErr != nil {
		return nil, liveErr
	}
	return out, liveErr
}

func (r *Registry) live(ctx context.Context, p *Provider, key KeyFunc) ([]Listed, error) {
	base, err := p.ResolvedBaseURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	if p.Style == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if !p.NoKey && p.Key != "" {
		k, err := key(p.Key)
		if err != nil {
			return nil, fmt.Errorf("%s key: %w", p.ID, err)
		}
		if k == "" {
			return nil, fmt.Errorf("%s: no key (%s)", p.ID, p.Key)
		}
		if p.Style == "anthropic" {
			req.Header.Set("x-api-key", k)
			req.Header.Set("anthropic-version", "2023-06-01")
		} else {
			req.Header.Set("Authorization", "Bearer "+k)
		}
	}
	hdr, err := p.ResolveHeaders(key)
	if err != nil {
		return nil, err
	}
	for h, v := range hdr {
		req.Header.Set(h, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.ID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: GET /models: status %d", p.ID, resp.StatusCode)
	}
	// openai/anthropic/openrouter/ollama/lmstudio all answer {"data":[{"id":...}]};
	// openrouter adds context_length.
	var body struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
		Models []struct { // gemini native shape, in case a baseURL points there
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s: models: %w", p.ID, err)
	}
	var out []Listed
	for _, d := range body.Data {
		out = append(out, Listed{ID: d.ID, Context: d.ContextLength})
	}
	for _, m := range body.Models {
		out = append(out, Listed{ID: m.Name})
	}
	return out, nil
}

// acpLive opens one session with the agent (initialize, session/new) and
// reads the models it offers, then stops it.
func acpLive(ctx context.Context, p *Provider, argv []string) ([]Listed, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	argv = proctree.Guard(argv)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), p.Env...)
	dir, _ := os.MkdirTemp("", "karya-models")
	defer os.RemoveAll(dir)
	cmd.Dir = dir
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	// Agents are often launchers (npx, copilot): their whole tree goes, when
	// the listing ends or Karya does.
	kill, err := proctree.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.ID, err)
	}
	defer func() { stdin.Close(); kill(); cmd.Wait() }()
	dec := json.NewDecoder(stdout)
	call := func(id int, method string, params any) (json.RawMessage, error) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			return nil, err
		}
		for {
			var m struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := dec.Decode(&m); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", p.ID, method, err)
			}
			if m.Method != "" || m.ID == nil || *m.ID != id {
				continue // notifications and the agent's own requests
			}
			if m.Error != nil {
				return nil, fmt.Errorf("%s: %s: %s", p.ID, method, m.Error.Message)
			}
			return m.Result, nil
		}
	}
	if _, err := call(1, "initialize", map[string]any{"protocolVersion": 1,
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false}}); err != nil {
		return nil, err
	}
	res, err := call(2, "session/new", map[string]any{"cwd": dir, "mcpServers": []any{}})
	if err != nil {
		return nil, err
	}
	var sn struct {
		Models struct {
			Available []struct {
				ID   string `json:"modelId"`
				Name string `json:"name"`
			} `json:"availableModels"`
		} `json:"models"`
		ConfigOptions []struct {
			ID      string `json:"id"`
			Options []struct {
				Value string `json:"value"`
				Name  string `json:"name"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	json.Unmarshal(res, &sn)
	var out []Listed
	for _, m := range sn.Models.Available {
		out = append(out, Listed{ID: m.ID, Name: m.Name})
	}
	if len(out) == 0 {
		for _, o := range sn.ConfigOptions {
			if strings.EqualFold(o.ID, "model") {
				for _, v := range o.Options {
					out = append(out, Listed{ID: v.Value, Name: v.Name})
				}
			}
		}
	}
	for i, m := range out {
		if strings.EqualFold(m.Name, m.ID) {
			out[i].Name = ""
		}
	}
	return out, nil
}

// execLive runs an exec provider's ModelsCmd and reads its "<id>  <name>"
// lines.
func execLive(ctx context.Context, p *Provider) ([]Listed, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.ModelsCmd[0], p.ModelsCmd[1:]...)
	cmd.Env = append(os.Environ(), p.Env...)
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", p.ID, strings.Join(p.ModelsCmd, " "), err)
	}
	out := ParseModelLines(string(b))
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: %s: no models listed", p.ID, strings.Join(p.ModelsCmd, " "))
	}
	return out, nil
}

// ParseModelLines reads "<id>  <display name>" lines (tab or spaces apart).
// Banner lines ("Fetching available models...", "Models:") are skipped.
func ParseModelLines(s string) []Listed {
	var out []Listed
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasSuffix(line, "...") || strings.HasSuffix(line, ":") {
			continue
		}
		out = append(out, Listed{ID: f[0]})
	}
	return out
}
