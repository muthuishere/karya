package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/muthuishere/karya/core/hooks"
	"os"
	"path/filepath"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/providers"
)

// UseRegistry switches the engine to registry mode: sessions run def (a
// "provider/model") unless they chose another with SetModel. Choices are
// kept in .karya/session-models.json. def must resolve now.
func (e *Toolnexus) UseRegistry(r *providers.Registry, def string) error {
	res, err := r.Resolve(def)
	if err != nil {
		return err
	}
	e.reg, e.defRef = r, res.Ref()
	e.smodel = map[string]string{}
	if b, err := os.ReadFile(e.sessionModelsFile()); err == nil {
		json.Unmarshal(b, &e.smodel)
	}
	// The model last picked in this folder is the default for new sessions.
	if last := e.smodel[lastModelKey]; last != "" {
		if res, err := r.Resolve(last); err == nil {
			e.defRef = res.Ref()
		}
	}
	return nil
}

// lastModelKey holds, in session-models.json, the model last picked in this
// folder; new sessions start on it.
const lastModelKey = "@last"

// saveSessionModels writes e.smodel; the caller holds e.smu.
func (e *Toolnexus) saveSessionModels() {
	b, _ := json.MarshalIndent(e.smodel, "", "  ")
	os.MkdirAll(filepath.Dir(e.sessionModelsFile()), 0o700)
	os.WriteFile(e.sessionModelsFile(), b, 0o600)
}

// ReloadRegistry re-reads the config files (after /connect or an edit).
// Sessions drop their clients so the next turn uses the new settings.
func (e *Toolnexus) ReloadRegistry() (string, error) {
	reloadPrices()
	old, def := e.regState()
	if old == nil {
		return "", fmt.Errorf("no provider config in use")
	}
	r, err := providers.Load(old.Home, old.Root)
	if err != nil {
		return "", err
	}
	r.HasSecret = keys.Has
	keys.SetAliases(r.Secrets)
	if _, err := r.Resolve(def); err != nil {
		def = r.Model
	}
	res, err := r.Resolve(def)
	if err != nil {
		return "", err
	}
	e.smu.Lock()
	e.reg, e.defRef = r, res.Ref()
	e.smu.Unlock()
	e.cmu.Lock()
	for id, sc := range e.clients {
		sc.close()
		delete(e.clients, id)
	}
	e.cmu.Unlock()
	return fmt.Sprintf("reloaded %d providers; default %s", len(r.IDs()), res.Ref()), nil
}

// Registry is the provider registry (nil without one).
func (e *Toolnexus) Registry() *providers.Registry {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.reg
}

// regState is the registry and default, read together.
func (e *Toolnexus) regState() (*providers.Registry, string) {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.reg, e.defRef
}

func (e *Toolnexus) sessionModelsFile() string {
	return filepath.Join(e.root, ".karya", "session-models.json")
}

// ProviderFor is the Provider session's next turn uses. Keys resolve here,
// at the point of use, so a sec key is read only when a turn needs it.
func (e *Toolnexus) ProviderFor(session string) (Provider, error) {
	e.smu.Lock()
	reg, ref := e.reg, e.smodel[session]
	if ref == "" {
		ref = e.defRef
		// Pin the session to the model it started on, so a later pick
		// elsewhere does not move it when it is continued.
		if reg != nil && session != "" && ref != "" {
			e.smodel[session] = ref
			e.saveSessionModels()
		}
	}
	e.smu.Unlock()
	if reg == nil {
		p := e.provider
		p.Thinking, _ = e.thinkingFor(session, p)
		return p, nil
	}
	p, err := e.fromRef(reg, ref)
	if err != nil {
		return Provider{}, err
	}
	p.Thinking, _ = e.thinkingFor(session, p)
	return p, nil
}

func (e *Toolnexus) fromRef(reg *providers.Registry, ref string) (Provider, error) {
	res, err := reg.Resolve(ref)
	if err != nil {
		return Provider{}, err
	}
	p := Provider{Ref: res.Ref(), Model: res.Model, ContextWindow: res.Context, CompactFraction: e.provider.CompactFraction}
	m := res.P.Models[res.Model]
	p.MaxOutput, p.CompactAt = m.MaxOutput, m.CompactAt
	p.Thinking = res.P.Thinking
	if len(res.P.Params) > 0 || len(m.Params) > 0 {
		p.Params = make(map[string]any, len(res.P.Params)+len(m.Params))
		for k, v := range res.P.Params {
			p.Params[k] = v
		}
		for k, v := range m.Params {
			p.Params[k] = v
		}
	}
	if p.ContextWindow == 0 {
		p.ContextWindow = e.provider.ContextWindow // KARYA_CONTEXT_WINDOW; 0 = compaction assumes the default
	}
	if p.ContextWindow == 0 { // for display: the provider's cached model list (/models), else known family default
		if home, err := os.UserHomeDir(); err == nil {
			p.ListedWindow = providers.CachedContext(filepath.Join(home, ".karya", "cache"), res.P.ID, res.Model)
		}
		if p.ListedWindow == 0 {
			p.ListedWindow = providers.DefaultModelContext(res.P.ID, res.Model)
		}
	}
	if res.P.Kind == providers.KindACP || res.P.Kind == providers.KindExec {
		argv, err := reg.Argv(res.P)
		if err != nil {
			return Provider{}, err
		}
		p.ACPEnv = res.P.Env
		p.ACPModes = [2]string{res.P.AskMode, res.P.BypassMode}
		p.ACPModeArgs = [2][]string{res.P.AskArgs, res.P.BypassArgs}
		if res.P.Kind == providers.KindExec {
			p.Exec, p.ExecText, p.ExecModelArgs = argv, res.P.Format == "text", res.P.ModelArgs
		} else {
			p.ACP = argv
		}
		return p, nil
	}
	base, err := res.P.ResolvedBaseURL(keyValue)
	if err != nil {
		return Provider{}, err
	}
	p.BaseURL, p.Style, p.NoKey = base, tn.ClientStyle(res.P.Style), res.P.NoKey
	// A key or header from a ${command} (a gcloud token, say) expires: the
	// session's client is rebuilt once it is older than keys.CommandTTL.
	p.Dynamic = keys.HasCommand(res.P.Key)
	for _, v := range res.P.Headers {
		p.Dynamic = p.Dynamic || keys.HasCommand(v)
	}
	if !p.NoKey && res.P.Key != "" {
		k, err := keys.Resolve(res.P.Key)
		if err != nil {
			return Provider{}, fmt.Errorf("%s key %s: %w", res.P.ID, res.P.Key, err)
		}
		p.KeyEnv, p.KeyValue, p.KeyRef = k.Env, k.Value, res.P.Key
		if k.Env != "" && os.Getenv(k.Env) == "" {
			return Provider{}, fmt.Errorf("%s: $%s is not set (/connect %s)", res.P.ID, k.Env, res.P.ID)
		}
	}
	if len(res.P.Headers) > 0 {
		h, err := res.P.ResolveHeaders(keyValue)
		if err != nil {
			return Provider{}, err
		}
		p.Headers = h
	}
	return p, nil
}

// SetModel makes session run ref from its next turn. The session's client
// is dropped (its prompt cache starts cold on the new model). session ""
// changes this server's default for sessions that never chose.
func (e *Toolnexus) SetModel(session, ref string) (string, error) {
	reg, _ := e.regState()
	if reg == nil {
		return "", fmt.Errorf("no provider config: models come from KARYA_* env vars; add ~/.karya/karya.json to switch")
	}
	p, err := e.fromRef(reg, ref)
	if err != nil {
		return "", err
	}
	prev := e.ModelFor(session)
	e.inlineOff.Delete(session) // the model picked may take the images the last one refused
	switching := prev != p.Ref
	if switching {
		r := e.fireEvent(context.Background(), hooks.PreModelSwitch, session, map[string]any{"from": prev, "to": p.Ref})
		if err := blocked(hooks.PreModelSwitch, r); err != nil {
			return "", err
		}
		defer e.fireEvent(context.Background(), hooks.PostModelSwitch, session, map[string]any{"from": prev, "to": p.Ref})
	}
	// A pick also becomes the folder's default for new sessions.
	e.smu.Lock()
	e.defRef = p.Ref
	e.smodel[lastModelKey] = p.Ref
	if session != "" {
		e.smodel[session] = p.Ref
	}
	e.saveSessionModels()
	e.smu.Unlock()
	e.cmu.Lock()
	if sc := e.clients[session]; sc != nil {
		sc.close()
		delete(e.clients, session)
	}
	e.cmu.Unlock()
	note := ""
	if pp, _ := reg.Resolve(prev); pp.P != nil && (pp.P.Kind != p.kind() || pp.P.Style != string(p.Style)) {
		note = " (different wire style: earlier tool calls are replayed as history; if the provider rejects them, /clear)"
	}
	if prev == p.Ref {
		return p.Ref + " (unchanged)", nil
	}
	return prev + " → " + p.Ref + "; prompt cache starts cold" + note, nil
}

// SetSessionModel is SetModel for a fallback: only this session moves. The
// folder's @last pick (the default for new sessions) stays the user's own.
func (e *Toolnexus) SetSessionModel(session, ref string) (string, error) {
	reg, _ := e.regState()
	if reg == nil {
		return "", fmt.Errorf("no provider config")
	}
	p, err := e.fromRef(reg, ref)
	if err != nil {
		return "", err
	}
	prev := e.ModelFor(session)
	e.inlineOff.Delete(session)
	e.smu.Lock()
	e.smodel[session] = p.Ref
	e.saveSessionModels()
	e.smu.Unlock()
	e.cmu.Lock()
	if sc := e.clients[session]; sc != nil {
		sc.close()
		delete(e.clients, session)
	}
	e.cmu.Unlock()
	return prev + " → " + p.Ref, nil
}

func (p Provider) kind() string {
	if len(p.ACP) > 0 {
		return providers.KindACP
	}
	if len(p.Exec) > 0 {
		return providers.KindExec
	}
	return providers.KindHTTP
}

// keyValue resolves a key reference for a models listing.
func keyValue(ref string) (string, error) {
	k, err := keys.Resolve(ref)
	if err != nil {
		return "", err
	}
	if k.Value != "" {
		return k.Value, nil
	}
	return os.Getenv(k.Env), nil
}
