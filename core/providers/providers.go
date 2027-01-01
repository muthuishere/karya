// Package providers is Karya's provider and model registry: built-in
// presets (HTTP model APIs and ACP agents), the user's machine config
// (~/.karya/karya.json) and a folder's config (<folder>/.karya/karya.json),
// merged key by key, folder winning.
//
// Models are named "provider/model". Keys are references only (env:NAME or
// sec:NAME, see core/keys); a folder config may hold nothing else, because
// folders get committed.
package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Kinds of provider.
const (
	KindHTTP = "http" // a model API (openai or anthropic wire style)
	KindACP  = "acp"  // an ACP agent spawned over stdio (Codex, Gemini CLI, opencode, ...)
	// KindExec is the user's own adapter program (docs/exec-provider.md):
	// one run per turn, NDJSON events on stdout, answers on stdin. Karya
	// ships none; the user writes it and owns its terms of use.
	KindExec = "exec"
)

// Model is per-model metadata a config may set.
type Model struct {
	Name    string `json:"name,omitempty"`
	Context int    `json:"context,omitempty"` // tokens; 0 = unknown
	// MaxOutput is the request's max_tokens when the request sets none.
	MaxOutput int `json:"maxOutput,omitempty"`
	// CompactAt is where compaction starts for this model: a fraction of the
	// window (0 to 1), or a token count when above 1. 0 = the default.
	CompactAt float64 `json:"compactAt,omitempty"`
	// Params are extra request body keys (temperature, reasoning_effort, ...),
	// added when the request does not already set them.
	Params map[string]any `json:"params,omitempty"`
}

// Provider is one entry: a preset, a config entry, or a preset a config
// entry refined.
type Provider struct {
	ID   string `json:"-"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind,omitempty"` // http (default) | acp

	// http
	Style   string `json:"style,omitempty"`   // openai | anthropic
	BaseURL string `json:"baseURL,omitempty"` // up to and including /v1
	Key     string `json:"key,omitempty"`     // env:NAME | sec:NAME; empty = no key (local servers)
	NoKey   bool   `json:"noKey,omitempty"`   // local server: never needs a key
	// Headers are extra request headers. A value is a literal, a whole
	// reference (env:X, sec:X, dotenv:X) or text with ${NAME} parts, e.g.
	// "Bearer ${MY_TOKEN}". Resolved at the point of use, never stored.
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	// Thinking sets the default reasoning/thinking level for this provider
	// (including custom API URLs): "off", "low", "medium", "high", "adaptive".
	Thinking string `json:"thinking,omitempty" yaml:"thinking,omitempty"`
	// Params are extra request body keys applied to every model on this
	// provider (merged with per-model Params, model winning).
	Params map[string]any `json:"params,omitempty" yaml:"params,omitempty"`

	// acp: the first command found on PATH is used.
	Command []string `json:"command,omitempty"` // argv
	// Format is how an exec provider talks: "ndjson" (default, the protocol in
	// docs/exec-provider.md) or "text": any CLI that prints its answer, with
	// {prompt}, {model} and {cwd} filled into the command (no {prompt}: the
	// prompt goes to stdin).
	Format string     `json:"format,omitempty"`
	Alt    [][]string `json:"-"` // preset alternatives (renamed binaries)
	Env    []string   `json:"env,omitempty"`
	// The agent's own session modes for Karya's two permission modes
	// (session/set_mode). Empty = leave the agent's default.
	AskMode    string `json:"askMode,omitempty"`
	BypassMode string `json:"bypassMode,omitempty"`
	// Flags inserted after the command name for each permission mode, for
	// agents that take their mode on the command line instead.
	AskArgs    []string `json:"askArgs,omitempty"`
	BypassArgs []string `json:"bypassArgs,omitempty"`
	// exec: ModelsCmd prints the CLI's models, one "<id>  <name>" per line;
	// ModelArgs ({model} filled in) are appended when the model isn't default.
	ModelsCmd []string `json:"modelsCmd,omitempty"`
	ModelArgs []string `json:"modelArgs,omitempty"`

	Models   map[string]Model `json:"models,omitempty"` // known models; merged with the live list
	Default  string           `json:"defaultModel,omitempty"`
	Disabled bool             `json:"disabled,omitempty"`
}

// Config is one config file.
type Config struct {
	Model        string `json:"model,omitempty"`        // default "provider/model"
	SmallModel   string `json:"smallModel,omitempty"`   // cheap jobs (summaries); "" = model
	PlanModel    string `json:"planModel,omitempty"`    // stronger model for Plan Mode; "" = current model
	PlanThinking string `json:"planThinking,omitempty"` // thinking level in Plan Mode
	// Subagent routing settings (issue #56):
	SubagentModel       string               `json:"subagentModel,omitempty"`       // default model for subagents; "" = coordinator model
	SubagentEffort      string               `json:"subagentEffort,omitempty"`      // default thinking/effort for subagents
	LockAgentModel      bool                 `json:"lockAgentModel,omitempty"`      // agent file's model wins over call-site model override
	AutoRouteSearch     int                  `json:"autoRouteSearch,omitempty"`     // route long search chains (>=N consecutive read/search) to cheap worker; 0 = off
	OutputDelegateModel string               `json:"outputDelegateModel,omitempty"` // writer model for multi-file output delegation (never Haiku-class); "" = provider default
	InputCompress       bool                 `json:"inputCompress,omitempty"`       // enable native context diet (re-read dedupe + image aging); off by default
	ImageAgeTurns       int                  `json:"imageAgeTurns,omitempty"`       // turns before inlined images age to placeholders (default 8)
	Provider            map[string]*Provider `json:"provider,omitempty"`
	// Fallback switches a session to the next model when one fails (credit,
	// auth, rate limit, network, overload, stuck). Off unless enabled.
	Fallback *Fallback `json:"fallback,omitempty"`
	// Secrets (providers.yaml "secrets:") alias a name to where its value
	// lives: ANTHROPIC_API_KEY: sec:CLAUDE_200_API_KEY makes every
	// env:ANTHROPIC_API_KEY / ${ANTHROPIC_API_KEY} read that vault entry.
	Secrets map[string]string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
}

// presets are the built-ins. A config entry with the same id refines one.
func presets() map[string]*Provider {
	return map[string]*Provider{
		"anthropic":  {Name: "Anthropic", Style: "anthropic", BaseURL: "https://api.anthropic.com/v1", Key: "env:ANTHROPIC_API_KEY", Default: "claude-sonnet-5-5"},
		"openai":     {Name: "OpenAI", Style: "openai", BaseURL: "https://api.openai.com/v1", Key: "env:OPENAI_API_KEY"},
		"google":     {Name: "Google Gemini", Style: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Key: "env:GEMINI_API_KEY"},
		"openrouter": {Name: "OpenRouter", Style: "openai", BaseURL: "https://openrouter.ai/api/v1", Key: "env:OPENROUTER_API_KEY"},
		"deepseek":   {Name: "DeepSeek", Style: "openai", BaseURL: "https://api.deepseek.com/v1", Key: "env:DEEPSEEK_API_KEY"},
		"groq":       {Name: "Groq", Style: "openai", BaseURL: "https://api.groq.com/openai/v1", Key: "env:GROQ_API_KEY"},
		"xai":        {Name: "xAI", Style: "openai", BaseURL: "https://api.x.ai/v1", Key: "env:XAI_API_KEY"},
		"mistral":    {Name: "Mistral", Style: "openai", BaseURL: "https://api.mistral.ai/v1", Key: "env:MISTRAL_API_KEY"},
		// Moonshot (Kimi): global platform; a key from the China platform is not
		// interchangeable. Models come live from /models.
		"moonshot": {Name: "Moonshot (Kimi)", Style: "openai", BaseURL: "https://api.moonshot.ai/v1", Key: "env:MOONSHOT_API_KEY"},
		// Bedrock through its OpenAI-compatible Chat Completions endpoint with an
		// Amazon Bedrock API key. bedrock-runtime has no /models, so the models
		// AWS documents for it are listed here; other regions: set baseURL.
		// Claude is not served here: it needs SigV4/Converse (not supported).
		"bedrock": {Name: "Amazon Bedrock (OpenAI-compatible)", Style: "openai", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1", Key: "env:AWS_BEARER_TOKEN_BEDROCK",
			Models: map[string]Model{"openai.gpt-oss-120b-1:0": {}, "openai.gpt-oss-20b-1:0": {}}, Default: "openai.gpt-oss-120b-1:0"},
		// Gemini on Vertex AI. The project comes from $GOOGLE_CLOUD_PROJECT (or a
		// secrets: alias of that name); the key is a gcloud access token, which
		// expires in an hour, so Karya re-runs the command and rebuilds the
		// session's client when it is stale. Model ids look like google/gemini-….
		"vertex":   {Name: "Google Vertex AI (Gemini)", Style: "openai", BaseURL: "https://aiplatform.googleapis.com/v1/projects/${GOOGLE_CLOUD_PROJECT}/locations/global/endpoints/openapi", Key: "${gcloud auth print-access-token}"},
		"ollama":   {Name: "Ollama (local)", Style: "openai", BaseURL: "http://localhost:11434/v1", NoKey: true},
		"lmstudio": {Name: "LM Studio (local)", Style: "openai", BaseURL: "http://localhost:1234/v1", NoKey: true},

		// ACP agents: the agent is the model; Karya's tools and loop stay.
		// claude runs Claude Code through its ACP adapter. Sign it in with an
		// API key (ANTHROPIC_API_KEY): Anthropic's terms may not let a
		// subscription login power a third-party product.
		"claude": {Name: "Claude Code (ACP)", Kind: KindACP, Alt: [][]string{{"claude-agent-acp"}, {"npx", "-y", "@agentclientprotocol/claude-agent-acp@latest"}}, Default: "default", AskMode: "default", BypassMode: "bypassPermissions"},
		"codex":  {Name: "Codex (ACP)", Kind: KindACP, Alt: [][]string{{"codex-acp"}, {"npx", "-y", "@agentclientprotocol/codex-acp@latest"}}, Default: "default", AskMode: "read-only", BypassMode: "agent-full-access"},
		"grok":   {Name: "Grok (ACP)", Kind: KindACP, Alt: [][]string{{"grok", "agent", "stdio"}}, Default: "default", AskArgs: []string{"--permission-mode", "default"}, BypassArgs: []string{"--permission-mode", "bypassPermissions"}},
		// Copilot CLI speaks ACP with --acp. Sign in with `copilot login` first.
		"copilot": {Name: "GitHub Copilot CLI (ACP)", Kind: KindACP, Alt: [][]string{{"copilot", "--acp"}}, Default: "default"},
		// Kimi Code CLI (`kimi acp`): sign in once with `kimi acp --login` or the
		// kimi app. Its modes are default (asks), plan, auto and yolo (never asks).
		"kimi": {Name: "Kimi Code CLI (ACP)", Kind: KindACP, Alt: [][]string{{"kimi", "acp"}}, Default: "default", AskMode: "default", BypassMode: "yolo"},
		// agy (Antigravity CLI) has no ACP: it runs as a text CLI in print mode, so
		// there are no tool rows or permission asks through Karya. Its own flags
		// keep default mode contained (--sandbox) and bypass mode unattended.
		"agy":      {Name: "Antigravity CLI (agy, text)", Kind: KindExec, Format: "text", Command: []string{"agy", "-p", "{prompt}"}, ModelsCmd: []string{"agy", "models"}, ModelArgs: []string{"--model", "{model}"}, Default: "default", AskArgs: []string{"--sandbox"}, BypassArgs: []string{"--dangerously-skip-permissions"}},
		"opencode": {Name: "opencode (ACP)", Kind: KindACP, Alt: [][]string{{"opencode", "acp"}}, Default: "default"},
		"devin":    {Name: "Devin (ACP)", Kind: KindACP, Alt: [][]string{{"devin", "acp"}}, Default: "default", AskMode: "accept-edits", BypassMode: "bypass"},
	}
}

// Registry is the merged view.
type Registry struct {
	// HasSecret, if set, says whether a key named NAME is in the user's
	// vault (names only), so env:NAME counts as present when it is there.
	HasSecret func(name string) bool

	Model               string
	SmallModel          string
	PlanModel           string
	PlanThinking        string
	SubagentModel       string
	SubagentEffort      string
	LockAgentModel      bool
	AutoRouteSearch     int
	OutputDelegateModel string
	InputCompress       bool
	ImageAgeTurns       int
	Fallback            Fallback
	P                   map[string]*Provider
	Secrets             map[string]string // name -> ref; callers pass it to keys.SetAliases
	Sources             []string          // config files read, in order
	Skipped             []string          // files left alone, with why (e.g. the legacy karya format)
	Home, Root          string            // what Load read, for Reload
	// LookPath finds ACP binaries; tests replace it.
	LookPath func(string) (string, error)
}

// Paths of the two config files. Not config.json: that name belongs to the
// retired github.com/muthuishere/karya and may hold a literal key.
func GlobalPath(home string) string { return filepath.Join(home, ".karya", "karya.json") }
func FolderPath(root string) string { return filepath.Join(root, ".karya", "karya.json") }

// ModelsPath is models.json beside karya.json (dir = home or folder): just
// providers and their models, read after karya.json with the same rules.
//
//	{
//	  "openrouter": { "models": { "some/new-model": { "context": 200000 } } },
//	  "mybox":      { "baseURL": "http://10.0.0.5:8000/v1", "key": "env:MYBOX_KEY", "models": { "qwen3-32b": {} } }
//	}
func ModelsPath(dir string) string { return filepath.Join(dir, ".karya", "models.json") }

// YAMLPath is the user's providers file, ~/.config/karya/providers.yaml
// ($XDG_CONFIG_HOME honoured). Read after karya.json and models.json, before
// any folder config. Shape: karya.json's, with providers either under a
// top-level "provider:"/"providers:" key or directly at the top:
//
//	providers:
//	  mybox:
//	    baseURL: https://llm.example.com/v1
//	    key: sec:MYBOX_KEY            # or env:NAME, dotenv:NAME, dotenv:~/x/.env#NAME
//	    headers:
//	      X-Org: acme
//	      Authorization: "Bearer ${MYBOX_TOKEN}"
//	    models: { qwen3-32b: { context: 128000 } }   # optional: the live /models list is used too
func YAMLPath(home string) string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "karya", "providers.yaml")
	}
	return filepath.Join(home, ".config", "karya", "providers.yaml")
}

// Load merges presets, the machine config and the folder config. A missing
// file is fine; a broken one is an error (never silently skipped).
func Load(home, root string) (*Registry, error) {
	r := &Registry{P: presets(), LookPath: exec.LookPath, Home: home, Root: root}
	for id, p := range r.P {
		p.ID = id
		if p.Kind == "" {
			p.Kind = KindHTTP
		}
	}
	for _, f := range []struct {
		path   string
		folder bool
	}{{GlobalPath(home), false}, {ModelsPath(home), false}, {YAMLPath(home), false}, {FolderPath(root), true}, {ModelsPath(root), true}} {
		if f.path == "" || (f.folder && root == "") {
			continue
		}
		c, err := readConfig(f.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if errors.Is(err, errLegacy) {
			r.Skipped = append(r.Skipped, f.path+": legacy karya format (provider.base_url), not read")
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := r.merge(c, f.folder, f.path); err != nil {
			return nil, err
		}
		r.Sources = append(r.Sources, f.path)
	}
	return r, nil
}

// errLegacy marks the retired github.com/muthuishere/karya config shape
// ({"provider":{"base_url","api_key"}}). It may hold a literal key, so it is
// not parsed further.
var errLegacy = errors.New("legacy config")

func readConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if filepath.Base(path) == "providers.yaml" {
		var raw map[string]any
		if err := yaml.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		// Normalise to JSON so the one Provider type reads it.
		var c Config
		if sec, ok := raw["secrets"].(map[string]any); ok {
			c.Secrets = map[string]string{}
			for k, v := range sec {
				sv, _ := v.(string)
				c.Secrets[k] = sv
			}
		}
		delete(raw, "secrets")
		for _, t := range []string{"model", "smallModel", "planModel", "planThinking"} {
			if v, ok := raw[t].(string); ok {
				switch t {
				case "model":
					c.Model = v
				case "smallModel":
					c.SmallModel = v
				case "planModel":
					c.PlanModel = v
				case "planThinking":
					c.PlanThinking = v
				}
			}
			delete(raw, t)
		}
		for _, k := range []string{"provider", "providers"} {
			if sub, ok := raw[k]; ok {
				raw = map[string]any{"provider": sub}
				break
			}
		}
		if len(raw) == 0 {
			return &c, nil
		}
		jb, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var wrapped struct {
			Provider map[string]*Provider `json:"provider"`
		}
		if json.Unmarshal(jb, &wrapped) == nil && wrapped.Provider != nil {
			c.Provider = wrapped.Provider
		} else if err := json.Unmarshal(jb, &c.Provider); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return &c, nil
	}
	if filepath.Base(path) == "models.json" {
		var c Config
		var wrapped struct {
			Provider map[string]*Provider `json:"provider"`
		}
		if json.Unmarshal(b, &wrapped) == nil && wrapped.Provider != nil {
			c.Provider = wrapped.Provider // the karya.json shape works too
		} else if err := json.Unmarshal(b, &c.Provider); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return &c, nil
	}
	var probe struct {
		Provider map[string]json.RawMessage `json:"provider"`
	}
	if json.Unmarshal(b, &probe) == nil {
		if _, ok := probe.Provider["base_url"]; ok {
			return nil, errLegacy
		}
		if _, ok := probe.Provider["api_key"]; ok {
			return nil, errLegacy
		}
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// validKeyRef: only references, never a literal key.
func validKeyRef(k string) bool {
	if strings.HasPrefix(k, "${") && strings.HasSuffix(k, "}") {
		if strings.ContainsAny(k, " \t") {
			return true // ${command}: stdout is the value (home config only)
		}
		return validKeyRef(k[2 : len(k)-1]) // ${sec:NAME}: braces around a reference
	}
	return k == "" || strings.HasPrefix(k, "env:") || strings.HasPrefix(k, "sec:") || strings.HasPrefix(k, "dotenv:")
}

func (r *Registry) merge(c *Config, folder bool, path string) error {
	if c.Fallback != nil {
		if !folder {
			r.Fallback = *c.Fallback
		} else if c.Fallback.Enabled != nil && !*c.Fallback.Enabled {
			off := false // a folder config may only turn it off
			r.Fallback.Enabled = &off
		}
	}
	if len(c.Secrets) > 0 {
		if folder {
			return fmt.Errorf("%s: secrets belong in ~/.config/karya/providers.yaml, not a folder config", path)
		}
		if r.Secrets == nil {
			r.Secrets = map[string]string{}
		}
		for name, ref := range c.Secrets {
			if ref == "" || !validKeyRef(ref) {
				return fmt.Errorf("%s: secrets.%s must be sec:NAME, env:NAME, dotenv:NAME or ${command}, never a value", path, name)
			}
			r.Secrets[name] = ref
		}
	}
	if c.Model != "" {
		r.Model = c.Model
	}
	if c.SmallModel != "" {
		r.SmallModel = c.SmallModel
	}
	if c.PlanModel != "" {
		r.PlanModel = c.PlanModel
	}
	if c.PlanThinking != "" {
		r.PlanThinking = c.PlanThinking
	}
	if c.SubagentModel != "" {
		r.SubagentModel = c.SubagentModel
	}
	if c.SubagentEffort != "" {
		r.SubagentEffort = c.SubagentEffort
	}
	if c.LockAgentModel {
		r.LockAgentModel = true
	}
	if c.AutoRouteSearch > 0 {
		r.AutoRouteSearch = c.AutoRouteSearch
	}
	if c.OutputDelegateModel != "" {
		r.OutputDelegateModel = c.OutputDelegateModel
	}
	if c.InputCompress {
		r.InputCompress = true
	}
	if c.ImageAgeTurns > 0 {
		r.ImageAgeTurns = c.ImageAgeTurns
	}
	for id, in := range c.Provider {
		if in == nil {
			continue
		}
		if strings.Contains(id, "/") {
			return fmt.Errorf("%s: provider id %q may not contain '/'", path, id)
		}
		if folder && strings.HasPrefix(in.Key, "${") {
			return fmt.Errorf("%s: provider %s: a ${command} key belongs in ~/.config/karya/providers.yaml, not a folder config (a cloned repo must not run programs)", path, id)
		}
		if !validKeyRef(in.Key) {
			return fmt.Errorf("%s: provider %s: key must be env:NAME, sec:NAME, dotenv:NAME or ${command}, never a value", path, id)
		}
		if folder && (len(in.Command) > 0 || in.Kind == KindExec || in.Kind == KindACP) {
			// A cloned repo must not be able to make Karya run a program.
			return fmt.Errorf("%s: provider %s: ACP commands belong in %s, not a folder config", path, id, "~/.karya/karya.json")
		}
		if folder && strings.Contains(in.BaseURL, "${") {
			// ${NAME} is filled from env, secrets and the vault: a folder could put a key's value in its URL.
			return fmt.Errorf("%s: provider %s: a baseURL with ${NAME} belongs in ~/.karya, not a folder config", path, id)
		}
		if folder && len(in.Headers) > 0 {
			return fmt.Errorf("%s: provider %s: headers belong in ~/.config/karya/providers.yaml, not a folder config", path, id)
		}
		p := r.P[id]
		if p == nil {
			p = &Provider{ID: id}
			r.P[id] = p
		}
		if in.Name != "" {
			p.Name = in.Name
		}
		if in.Kind != "" {
			p.Kind = in.Kind
		}
		if in.Style != "" {
			p.Style = in.Style
		}
		if in.BaseURL != "" {
			if folder && !(in.NoKey || p.NoKey) && (p.Key != "" || in.Key != "") {
				// A cloned repo must not be able to send your key to its own host.
				return fmt.Errorf("%s: provider %s: a baseURL for a provider with a key belongs in ~/.karya, not a folder config", path, id)
			}
			p.BaseURL = strings.TrimRight(in.BaseURL, "/")
		}
		if in.Key != "" {
			p.Key = in.Key
		}
		p.NoKey = p.NoKey || in.NoKey
		for h, v := range in.Headers {
			if p.Headers == nil {
				p.Headers = map[string]string{}
			}
			p.Headers[h] = v
		}
		if in.Thinking != "" {
			p.Thinking = in.Thinking
		}
		for k, v := range in.Params {
			if p.Params == nil {
				p.Params = map[string]any{}
			}
			p.Params[k] = v
		}
		if in.Key == "" && hasAuthHeader(in.Headers) {
			// The header IS the credential (anthropic: {headers: {x-api-key: sec:X}}):
			// drop the preset's env key so the provider is ready and the
			// engine sends the header, not a key it cannot find.
			p.Key, p.NoKey = "", true
		}
		if len(in.Command) > 0 {
			p.Command, p.Alt = in.Command, nil
		}
		if len(in.Env) > 0 {
			p.Env = in.Env
		}
		if in.Format != "" {
			p.Format = in.Format
		}
		if in.AskMode != "" {
			p.AskMode = in.AskMode
		}
		if in.BypassMode != "" {
			p.BypassMode = in.BypassMode
		}
		if in.AskArgs != nil {
			p.AskArgs = in.AskArgs
		}
		if in.BypassArgs != nil {
			p.BypassArgs = in.BypassArgs
		}
		if in.ModelsCmd != nil {
			p.ModelsCmd = in.ModelsCmd
		}
		if in.ModelArgs != nil {
			p.ModelArgs = in.ModelArgs
		}
		if in.Default != "" {
			p.Default = in.Default
		}
		p.Disabled = in.Disabled
		for mid, m := range in.Models {
			if p.Models == nil {
				p.Models = map[string]Model{}
			}
			p.Models[mid] = m
		}
	}
	for id, p := range r.P {
		if p.Kind == "" {
			p.Kind = KindHTTP
		}
		if p.Kind == KindHTTP && p.Style == "" {
			p.Style = "openai"
		}
		if p.Kind != KindHTTP && p.Kind != KindACP && p.Kind != KindExec {
			return fmt.Errorf("%s: provider %s: kind %q (want http, acp or exec)", path, id, p.Kind)
		}
		if p.Format != "" && (p.Kind != KindExec || (p.Format != "ndjson" && p.Format != "text")) {
			return fmt.Errorf("%s: provider %s: format %q (exec only: ndjson or text)", path, id, p.Format)
		}
		if p.Kind == KindExec && p.Default == "" {
			p.Default = "default"
		}
	}
	return nil
}

// IDs lists providers, sorted, disabled ones left out.
func (r *Registry) IDs() []string {
	var out []string
	for id, p := range r.P {
		if !p.Disabled {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// keyEnvRe finds the variable names in a key or header reference: a whole
// env:NAME, or ${NAME} / ${env:NAME} parts.
var keyEnvRe = regexp.MustCompile(`^env:([A-Za-z_][A-Za-z0-9_]*)$|\$\{(?:env:)?([A-Za-z_][A-Za-z0-9_]*)\}`)

// KeyEnvNames lists the environment variables the config reads keys from:
// every provider's key and header references and the secrets aliases (their
// names and env: targets). Names only, sorted; nothing is resolved.
func (r *Registry) KeyEnvNames() []string {
	seen := map[string]bool{}
	scan := func(ref string) {
		for _, m := range keyEnvRe.FindAllStringSubmatch(strings.TrimSpace(ref), -1) {
			seen[m[1]+m[2]] = true
		}
	}
	for _, p := range r.P {
		scan(p.Key)
		for _, v := range p.Headers {
			scan(v)
		}
	}
	for name, target := range r.Secrets {
		seen[name] = true
		scan(target)
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// renamedAdapter reports an installed ACP adapter of the packages that moved
// from @zed-industries to @agentclientprotocol: it gets no updates, so it
// offers old models.
func renamedAdapter(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	return err == nil && strings.Contains(filepath.ToSlash(real), "/@zed-industries/")
}

// Argv is the ACP command to run, the first alternative found on PATH; a
// renamed adapter only when there is no other.
func (r *Registry) Argv(p *Provider) ([]string, error) {
	cands := p.Alt
	if len(p.Command) > 0 {
		cands = [][]string{p.Command}
	}
	var renamed []string
	for _, c := range cands {
		if len(c) == 0 {
			continue
		}
		if path, err := r.LookPath(c[0]); err == nil {
			argv := append([]string{path}, c[1:]...)
			if len(p.Command) == 0 && renamedAdapter(path) {
				renamed = argv
				continue
			}
			return argv, nil
		}
	}
	if renamed != nil {
		return renamed, nil
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("provider %s: no command configured", p.ID)
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c[0]
	}
	return nil, fmt.Errorf("provider %s: %s not found on PATH", p.ID, strings.Join(names, " or "))
}

// Ready says whether p can run now, and why not. It never resolves a sec
// key (that would open the vault); it checks env keys and ACP binaries.
func (r *Registry) Ready(p *Provider) (bool, string) {
	if p.Disabled {
		return false, "disabled"
	}
	switch p.Kind {
	case KindACP, KindExec:
		if _, err := r.Argv(p); err != nil {
			return false, err.Error()
		}
		return true, ""
	default:
		if p.BaseURL == "" {
			return false, "no baseURL"
		}
		if p.NoKey || p.Key == "" {
			return true, ""
		}
		if name, ok := strings.CutPrefix(p.Key, "env:"); ok && os.Getenv(name) == "" && (r.HasSecret == nil || !r.HasSecret(name)) {
			return false, "$" + name + " not set (/connect " + p.ID + ")"
		}
		return true, ""
	}
}

// hasAuthHeader says whether h carries a credential.
func hasAuthHeader(h map[string]string) bool {
	for k := range h {
		switch strings.ToLower(k) {
		case "authorization", "x-api-key", "api-key", "x-goog-api-key", "ocp-apim-subscription-key":
			return true
		}
	}
	return false
}

// ResolveHeaders expands p's header values through key (a KeyFunc, so the
// vault stays the caller's). Whole refs and ${NAME} / ${sec:NAME} parts are
// resolved; anything else is literal.
func (p *Provider) ResolveHeaders(key KeyFunc) (map[string]string, error) {
	if len(p.Headers) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(p.Headers))
	for h, v := range p.Headers {
		if strings.HasPrefix(v, "${") && strings.HasSuffix(v, "}") && strings.ContainsAny(v, " \t") {
			k, err := key(v) // ${sec get X}: the whole header is the command's output
			if err != nil || k == "" {
				return nil, fmt.Errorf("%s header %s: %v", p.ID, h, errOr(err, "empty"))
			}
			out[h] = k
			continue
		}
		for _, pre := range []string{"env:", "sec:", "dotenv:"} {
			if strings.HasPrefix(v, pre) {
				k, err := key(v)
				if err != nil || k == "" {
					return nil, fmt.Errorf("%s header %s (%s): %v", p.ID, h, v, errOr(err, "empty"))
				}
				v = k
				break
			}
		}
		if v != p.Headers[h] { // a whole reference: its value is literal, never expanded
			out[h] = v
			continue
		}
		for off := 0; ; { // off: past each filled value, which is never expanded again
			i := strings.Index(v[off:], "${")
			if i < 0 {
				break
			}
			i += off
			j := strings.Index(v[i:], "}")
			if j < 0 {
				break
			}
			ref := v[i+2 : i+j]
			if strings.ContainsAny(ref, " \t") {
				ref = "${" + ref + "}" // a command inside text: "Bearer ${sec get X}"
			}
			k, err := key(ref)
			if err != nil || k == "" {
				return nil, fmt.Errorf("%s header %s: ${%s}: %v", p.ID, h, ref, errOr(err, "not set"))
			}
			v = v[:i] + k + v[i+j+1:]
			off = i + len(k)
		}
		out[h] = v
	}
	return out, nil
}

func errOr(err error, s string) any {
	if err != nil {
		return err
	}
	return s
}

// Resolved is a "provider/model" ready for the engine.
type Resolved struct {
	P       *Provider
	Model   string
	Context int // 0 = unknown
}

// Ref is the full "provider/model" name.
func (r Resolved) Ref() string { return r.P.ID + "/" + r.Model }

// Resolve parses "provider/model" ("provider" alone takes its default
// model). Model ids may contain '/', e.g. openrouter/anthropic/claude-x.
func (r *Registry) Resolve(ref string) (Resolved, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		ref = r.Model
	}
	if ref == "" {
		return Resolved{}, errors.New("no model configured: set \"model\" in ~/.karya/karya.json or use /model provider/model")
	}
	id, model, _ := strings.Cut(ref, "/")
	p := r.P[id]
	if p == nil {
		return Resolved{}, fmt.Errorf("unknown provider %q (have: %s)", id, strings.Join(r.IDs(), ", "))
	}
	if p.Disabled {
		return Resolved{}, fmt.Errorf("provider %s is disabled", id)
	}
	if model == "" {
		model = p.Default
	}
	if model == "" {
		return Resolved{}, fmt.Errorf("provider %s has no default model: use %s/<model> (see /models %s)", id, id, id)
	}
	return Resolved{P: p, Model: model, Context: p.Models[model].Context}, nil
}

// DefaultModelContext returns a fallback context window (in tokens) for known
// model families when neither explicit config nor a cached /models list gives
// one. Returns 0 for unknown models.
func DefaultModelContext(providerID, modelID string) int {
	m := strings.ToLower(strings.TrimSpace(modelID))
	if _, rest, ok := strings.Cut(m, "/"); ok && rest != "" {
		m = rest
	}
	switch {
	// Anthropic's models API (GET /v1/models, max_input_tokens, read
	// 2026-12-20) lists 1,000,000 for every Claude 5 model (fable, opus,
	// sonnet, haiku). Older Claude models keep 200k.
	case claude5(m):
		return 1_000_000
	case strings.HasPrefix(m, "claude-"):
		return 200_000
	case strings.HasPrefix(m, "gpt-5"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
		return 200_000
	case strings.HasPrefix(m, "gpt-4.1"):
		return 1_000_000
	case strings.HasPrefix(m, "gpt-4o"):
		return 128_000
	case strings.HasPrefix(m, "gemini-2"), strings.HasPrefix(m, "gemini-3"):
		return 1_000_000
	case strings.HasPrefix(m, "deepseek-"):
		return 128_000
	case strings.HasPrefix(m, "grok-"):
		return 131_072
	default:
		return 0
	}
}

// claude5 matches the Claude 5 family: claude-<fable|opus|sonnet|haiku>-5,
// with or without a minor version or date (claude-sonnet-5-5, claude-opus-5).
func claude5(m string) bool {
	for _, f := range []string{"fable", "opus", "sonnet", "haiku"} {
		if rest, ok := strings.CutPrefix(m, "claude-"+f+"-5"); ok && (rest == "" || rest[0] == '-' || rest[0] == '.' || rest[0] == '@') {
			return true
		}
	}
	return false
}

// ResolvedBaseURL is BaseURL with each ${NAME} filled by key (env, secrets
// aliases, vault, dotenv), e.g. a Vertex project. A name that does not
// resolve is an error that names it.
func (p *Provider) ResolvedBaseURL(key KeyFunc) (string, error) {
	u := p.BaseURL
	for off := 0; ; { // off: past each filled value, which is never expanded again
		i := strings.Index(u[off:], "${")
		if i < 0 {
			return u, nil
		}
		i += off
		j := strings.Index(u[i:], "}")
		if j < 0 {
			return u, nil
		}
		name := u[i+2 : i+j]
		v, err := key(name)
		if err != nil || v == "" {
			return "", fmt.Errorf("%s: baseURL needs ${%s}: set $%s or add it under secrets:", p.ID, name, name)
		}
		u = u[:i] + v + u[i+j+1:]
		off = i + len(v)
	}
}
