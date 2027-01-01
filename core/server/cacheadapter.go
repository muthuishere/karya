package server

import (
	"encoding/json"
	"net/url"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// CacheAdapter maps a CachePlan onto one provider wire style. It is the
// only place request bodies get cache marks: the main session applies it in
// its client's BodyTransform, sub-agents in their transport (childTransport),
// so a child is never sent uncached. Marks go on the request only; the
// stored transcript is never touched (every write is copy-on-write).
type CacheAdapter interface {
	// Name identifies the style in plans, logs and the cache query.
	Name() string
	// Layout drops the breakpoints the style cannot place from a new plan.
	Layout(p *CachePlan)
	// Apply shapes one request body from the plan, in place.
	Apply(body map[string]any, p *CachePlan)
	// Reports: the provider returns cache usage, so a miss is an anomaly
	// worth a warning (cachetel.go).
	Reports() bool
	// MinPrefix is the prompt size (tokens) below which the provider may
	// cache nothing, so a miss there is not an anomaly.
	MinPrefix() int
}

// cacheRule picks an adapter from (style, host, model). The rules are data:
// a new upstream is a row, not a code path.
type cacheRule struct {
	Style       tn.ClientStyle
	Host        string // hostname or a parent domain; "" = any
	ModelPrefix string // "" = any
	Adapter     string
	Reports     bool
}

// cacheRules is evaluated top to bottom; the first match wins. Built per
// call so tests can point openRouterHost at a fake.
//
// Reports is set only where the provider both caches a repeated prefix and
// says so in its usage; elsewhere a zero cache read means nothing.
// Thresholds: the smallest cacheable prompt differs per model (1024 to 4096
// tokens on Anthropic's models, 1024 on OpenAI's), so the larger bound is used.
func cacheRules() []cacheRule {
	return []cacheRule{
		{Style: tn.StyleAnthropic, Adapter: adapterAnthropic, Reports: true},
		// OpenRouter serving Claude speaks OpenAI style but caches only what
		// carries cache_control: explicit breakpoints in the OpenAI shape.
		{Style: tn.StyleOpenAI, Host: openRouterHost, ModelPrefix: "anthropic/", Adapter: adapterOpenAIBreakpoints, Reports: true},
		{Style: tn.StyleOpenAI, Host: "api.openai.com", Adapter: adapterOpenAIKey, Reports: true},
		// Implicit caches: no marks, and no prompt_cache_key (not part of
		// their API). Their hit rates are best effort, so a low one is not
		// flagged; DeepSeek's hit count is still recorded.
		{Style: tn.StyleOpenAI, Host: "api.deepseek.com", Adapter: adapterImplicit},
		{Style: tn.StyleOpenAI, Host: "generativelanguage.googleapis.com", Adapter: adapterImplicit},
		// Every other OpenAI-style host keeps what it always got: the key.
		{Style: tn.StyleOpenAI, Adapter: adapterOpenAIKey},
	}
}

const (
	adapterAnthropic         = "anthropic"
	adapterOpenAIBreakpoints = "openai-breakpoints"
	adapterOpenAIKey         = "openai-key"
	adapterImplicit          = "implicit"
	adapterNone              = "none"
)

func (r cacheRule) match(p Provider) bool {
	if r.Style != p.Style {
		return false
	}
	if r.ModelPrefix != "" && !strings.HasPrefix(strings.ToLower(p.Model), r.ModelPrefix) {
		return false
	}
	if r.Host == "" {
		return true
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == r.Host || strings.HasSuffix(h, "."+r.Host)
}

// adapterFor is the provider's cache adapter.
func adapterFor(p Provider) CacheAdapter {
	for _, r := range cacheRules() {
		if r.match(p) {
			return newAdapter(r)
		}
	}
	return noneAdapter{}
}

func newAdapter(r cacheRule) CacheAdapter {
	switch r.Adapter {
	case adapterAnthropic:
		return anthropicAdapter{reports: r.Reports}
	case adapterOpenAIBreakpoints:
		return openAIBreakpointAdapter{reports: r.Reports}
	case adapterOpenAIKey:
		return openAIKeyAdapter{reports: r.Reports}
	case adapterImplicit:
		return implicitAdapter{reports: r.Reports}
	}
	return noneAdapter{}
}

// openRouterAnthropic: an OpenAI-style OpenRouter endpoint serving a Claude
// model, which caches only what is marked with cache_control.
func openRouterAnthropic(p Provider) bool {
	return adapterFor(p).Name() == adapterOpenAIBreakpoints
}

// ---- Anthropic Messages: cache_control on the last block of each segment ----

type anthropicAdapter struct{ reports bool }

func (anthropicAdapter) Name() string        { return adapterAnthropic }
func (a anthropicAdapter) Reports() bool     { return a.reports }
func (anthropicAdapter) MinPrefix() int      { return 4096 }
func (anthropicAdapter) Layout(p *CachePlan) {} // every segment end can carry a mark

func (anthropicAdapter) Apply(body map[string]any, p *CachePlan) {
	if p.sp != nil && p.sp.Context != "" {
		ttl, mark := p.ttlOf(segContext)
		var m any
		if mark {
			m = cacheMark(ttl)
		}
		prependContext(body, p.sp.Context, m)
	}
	if ttl, ok := p.ttlOf(segTools); ok {
		markLastTool(body, ttl)
	}
	if p.split() && p.sp != nil && splitSystem(body, p.sp, planMark(p, segSystemStatic), planMark(p, segSystemSession)) {
		// split into the static and session blocks
	} else if ttl, ok := p.ttlOf(segSystem); ok {
		markSystem(body, ttl)
	} else if ttl, ok := p.ttlOf(segSystemSession); ok { // a split plan on a body that is not the pinned prompt
		markSystem(body, ttl)
	}
	if ttl, ok := p.ttlOf(segTranscript); ok {
		markLastMessage(body, ttl)
	}
}

// planMark is the cache_control for segment id, or nil when it has none.
func planMark(p *CachePlan, id string) any {
	if ttl, ok := p.ttlOf(id); ok {
		return cacheMark(ttl)
	}
	return nil
}

// ---- OpenAI style with explicit breakpoints (OpenRouter serving Claude) ----

type openAIBreakpointAdapter struct{ reports bool }

func (openAIBreakpointAdapter) Name() string    { return adapterOpenAIBreakpoints }
func (a openAIBreakpointAdapter) Reports() bool { return a.reports }
func (openAIBreakpointAdapter) MinPrefix() int  { return 4096 }

// Layout: the system message, as its static and session blocks (tools travel
// in front of it, so the static mark covers them and sessions in any folder
// share that part), the latest user message, and the tool result after it.
func (openAIBreakpointAdapter) Layout(p *CachePlan) {
	for i := range p.Segments {
		s := &p.Segments[i]
		switch s.ID {
		case segTools, segContext:
			s.Breakpoint = false
		}
	}
}

func (openAIBreakpointAdapter) Apply(body map[string]any, p *CachePlan) {
	if p.sp != nil && p.sp.Context != "" {
		prependContext(body, p.sp.Context, nil)
	}
	setCacheKey(body, p)
	sysTTL, sysOK := p.ttlOf(segSystem)
	if !sysOK {
		sysTTL, sysOK = p.ttlOf(segSystemSession)
	}
	if p.split() && p.sp != nil && splitSystemMessage(body, p.sp, planMark(p, segSystemStatic), planMark(p, segSystemSession)) {
		sysOK = false // marked
	}
	msgTTL, msgOK := p.ttlOf(segTranscript)
	markOpenAIBreakpoints(body, sysTTL, sysOK, msgTTL, msgOK)
}

// ---- OpenAI style: prompt_cache_key, the prefix is cached automatically ----

type openAIKeyAdapter struct{ reports bool }

func (openAIKeyAdapter) Name() string    { return adapterOpenAIKey }
func (a openAIKeyAdapter) Reports() bool { return a.reports }
func (openAIKeyAdapter) MinPrefix() int  { return 1024 }
func (openAIKeyAdapter) Layout(p *CachePlan) {
	noBreakpoints(p)
}

func (openAIKeyAdapter) Apply(body map[string]any, p *CachePlan) {
	if p.sp != nil && p.sp.Context != "" {
		prependContext(body, p.sp.Context, nil)
	}
	setCacheKey(body, p)
}

// ---- implicit caches (DeepSeek, Gemini): stable ordering only ----

type implicitAdapter struct{ reports bool }

func (implicitAdapter) Name() string        { return adapterImplicit }
func (a implicitAdapter) Reports() bool     { return a.reports }
func (implicitAdapter) MinPrefix() int      { return 1024 }
func (implicitAdapter) Layout(p *CachePlan) { noBreakpoints(p) }
func (implicitAdapter) Apply(body map[string]any, p *CachePlan) {
	if p.sp != nil && p.sp.Context != "" {
		prependContext(body, p.sp.Context, nil)
	}
}

// noneAdapter: a style Karya does not cache for.
type noneAdapter struct{}

func (noneAdapter) Name() string        { return adapterNone }
func (noneAdapter) Reports() bool       { return false }
func (noneAdapter) MinPrefix() int      { return 0 }
func (noneAdapter) Layout(p *CachePlan) { noBreakpoints(p) }
func (noneAdapter) Apply(body map[string]any, p *CachePlan) {
	if p.sp != nil && p.sp.Context != "" {
		prependContext(body, p.sp.Context, nil)
	}
}

func noBreakpoints(p *CachePlan) {
	for i := range p.Segments {
		p.Segments[i].Breakpoint = false
	}
}

// setCacheKey sends prompt_cache_key: the plan's key (the session id), or
// one derived from the request's tools and system prompt (sub-agents: the
// same type shares a prefix, so it shares the key).
func setCacheKey(body map[string]any, p *CachePlan) {
	if p.Key != "" {
		body["prompt_cache_key"] = p.Key
		return
	}
	tools, sys := prefixParts(body)
	body["prompt_cache_key"] = "karya-" + shortHash(tools+"\x00"+sys)
}

// prefixParts are the request's tools and system prompt as JSON, the part
// of the prefix the plan expects to stay byte-stable.
func prefixParts(body map[string]any) (tools, system string) {
	t, _ := json.Marshal(body["tools"])
	if s, ok := body["system"]; ok {
		b, _ := json.Marshal(s)
		return string(t), string(b)
	}
	if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
		if r, _ := roleOf(msgs[0]); r == "system" {
			b, _ := json.Marshal(msgs[0])
			return string(t), string(b)
		}
	}
	return string(t), ""
}
