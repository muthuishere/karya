package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// A CachePlan is the session-owned description of the cacheable request
// prefix: which segments it has, in wire order, where the breakpoints go and
// how long each lives. It is computed when the session's client is built
// (a structural change: first turn, model switch, client rebuild), never per
// request, and every request of the session is marked from it by the
// provider's CacheAdapter (cacheadapter.go). Sub-agents get a plan of the same
// shape for their own prefix (childPlan).
//
// Segment order is the order the bytes go out, which is what a prefix cache
// keys on. For every wire style Karya speaks that is: tools, the system
// prompt (static part, then the session part), the moved session context at
// the front of the first user message, then the transcript. The spec lists
// the system before the tools; the Messages API puts tools first, so the plan
// follows the wire.
type CachePlan struct {
	Adapter  string         `json:"adapter"`
	Key      string         `json:"key,omitempty"` // prompt_cache_key (key-style adapters); "" = derive from the prefix
	Segments []CacheSegment `json:"segments"`
	Hash     string         `json:"hash"`

	sp *sessPrompt // the pinned prompt the system and context segments come from; nil for a child
}

// CacheSegment is one stable run of the prefix.
type CacheSegment struct {
	ID         string `json:"id"`
	Scope      string `json:"scope"`         // "folder" (shared by sessions of the folder) | "session"
	TTL        string `json:"ttl,omitempty"` // "" = the provider's short lifetime (5m), or "1h"
	Breakpoint bool   `json:"breakpoint"`
	Hash       string `json:"hash,omitempty"` // content hash where the plan knows the content
}

// Segment ids, in wire order.
const (
	segTools         = "tools"
	segSystemStatic  = "system_static"
	segSystemSession = "system_session"
	segSystem        = "system" // the whole system prompt, when it is not split
	segContext       = "env_context"
	segTranscript    = "transcript_tail"
)

// maxBreakpoints is Anthropic's limit on cache_control marks per request.
const maxBreakpoints = 4

// Segment returns the plan's segment id, or nil.
func (p *CachePlan) Segment(id string) *CacheSegment {
	if p == nil {
		return nil
	}
	for i := range p.Segments {
		if p.Segments[i].ID == id {
			return &p.Segments[i]
		}
	}
	return nil
}

// ttlOf is the segment's TTL and whether it carries a breakpoint.
func (p *CachePlan) ttlOf(id string) (string, bool) {
	s := p.Segment(id)
	if s == nil || !s.Breakpoint {
		return "", false
	}
	return s.TTL, true
}

// split reports whether the system prompt goes out as static + session blocks.
func (p *CachePlan) split() bool { return p.Segment(segSystemStatic) != nil }

// sessionPlan is the plan for a main session on adapter ad. The session
// sits idle between prompts, so its breakpoints take the 1-hour lifetime.
func sessionPlan(ad CacheAdapter, key string, sp *sessPrompt) *CachePlan {
	return buildPlan(ad, key, sp, "1h")
}

// childPlan is a sub-agent's plan: its own tools and system prompt, no
// session context, and the 5-minute lifetime (a child's loop has no idle
// gaps, and a 1-hour write costs twice as much). The key, where the style
// uses one, is derived from the prefix so children of one type share it.
func childPlan(ad CacheAdapter) *CachePlan {
	return buildPlan(ad, "", nil, "")
}

func buildPlan(ad CacheAdapter, key string, sp *sessPrompt, ttl string) *CachePlan {
	p := &CachePlan{Adapter: ad.Name(), Key: key, sp: sp}
	add := func(id, scope, hash string) {
		p.Segments = append(p.Segments, CacheSegment{ID: id, Scope: scope, TTL: ttl, Breakpoint: true, Hash: hash})
	}
	add(segTools, "folder", "")
	switch {
	case sp == nil:
		add(segSystem, "folder", "")
	case sp.Context == "" && sp.Static > 0 && sp.Static < len(sp.System):
		add(segSystemStatic, "folder", shortHash(sp.System[:sp.Static]))
		add(segSystemSession, "session", shortHash(sp.System[sp.Static:]))
	default:
		scope := "session"
		if sp.Context != "" && sp.Static == 0 {
			scope = "folder" // the session sections moved out: the system prompt is the folder's
		}
		add(segSystem, scope, shortHash(sp.System))
	}
	if sp != nil && sp.Context != "" {
		add(segContext, "session", shortHash(sp.Context))
	}
	add(segTranscript, "session", "")
	ad.Layout(p)
	normalizePlan(p)
	p.Hash = p.hash()
	return p
}

// normalizePlan enforces the provider rules every adapter shares: at most
// maxBreakpoints marks (the earliest system split goes first, then the
// earliest marks), and a longer-lived entry never after a shorter one.
func normalizePlan(p *CachePlan) {
	n := 0
	for _, s := range p.Segments {
		if s.Breakpoint {
			n++
		}
	}
	drop := func(ok func(CacheSegment) bool) {
		for i := range p.Segments {
			if n <= maxBreakpoints {
				return
			}
			if s := p.Segments[i]; s.Breakpoint && s.ID != segTranscript && ok(s) {
				p.Segments[i].Breakpoint = false
				n--
			}
		}
	}
	drop(func(s CacheSegment) bool { return s.ID == segSystemStatic })
	drop(func(CacheSegment) bool { return true })
	floor := 2
	for i := range p.Segments {
		s := &p.Segments[i]
		if !s.Breakpoint {
			continue
		}
		r := ttlRank(s.TTL)
		if r > floor {
			s.TTL = ttlName(floor)
			r = floor
		}
		floor = r
	}
}

func ttlRank(ttl string) int {
	if ttl == "1h" {
		return 2
	}
	return 1
}

func ttlName(rank int) string {
	if rank == 2 {
		return "1h"
	}
	return ""
}

func (p *CachePlan) hash() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s", p.Adapter, p.Key)
	for _, s := range p.Segments {
		fmt.Fprintf(h, "\x00%s|%s|%s|%t|%s", s.ID, s.Scope, s.TTL, s.Breakpoint, s.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// String is the plan in one line, for logs and the cache query.
func (p *CachePlan) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s plan %s:", p.Adapter, p.Hash)
	for _, s := range p.Segments {
		b.WriteString(" " + s.ID)
		if s.Breakpoint {
			ttl := s.TTL
			if ttl == "" {
				ttl = "5m"
			}
			b.WriteString("[bp " + ttl + "]")
		}
	}
	return b.String()
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
