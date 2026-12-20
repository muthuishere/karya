package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

func init() {
	queries["think"] = queryThink
}

type thinkingState struct {
	mu           sync.Mutex
	defaultLevel string            // set when /think runs before a session exists
	override     map[string]string // session -> normalized level ("off", "low", "medium", "high", "adaptive")
}

// ParseThinking normalizes a thinking/reasoning level for /think.
func ParseThinking(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off", "none", "disabled":
		return "off", nil
	case "low":
		return "low", nil
	case "medium", "on":
		return "medium", nil
	case "high":
		return "high", nil
	case "adaptive":
		return "adaptive", nil
	default:
		return "", fmt.Errorf("unknown thinking level %q (want: off, low, medium, high, adaptive, reset)", s)
	}
}

// thinkingFor resolves the effective thinking level for session on p and why.
// Precedence:
//  1. Session /think override
//  2. Pre-session /think default
//  3. planThinking (when session is in Plan Mode)
//  4. Provider config (p.Thinking)
//  5. KARYA_THINKING env var
//  6. Default: "off"
func (e *Toolnexus) thinkingFor(session string, p Provider) (string, string) {
	e.th.mu.Lock()
	ov := ""
	if session != "" {
		ov = e.th.override[session]
	}
	def := e.th.defaultLevel
	e.th.mu.Unlock()
	if ov != "" {
		return ov, "session override"
	}
	if def != "" {
		return def, "session override"
	}
	if e.InPlanMode(session) {
		if pt := e.planThinking(); pt != "" {
			return pt, "planThinking"
		}
	}
	if lv := strings.TrimSpace(p.Thinking); lv != "" {
		return lv, "provider config"
	}
	if env := strings.TrimSpace(os.Getenv("KARYA_THINKING")); env != "" {
		return env, "KARYA_THINKING"
	}
	return "off", "default"
}

// SetThinking sets or resets the session-scoped thinking level and drops the
// session's client so the next turn rebuilds its request body transform.
func (e *Toolnexus) SetThinking(session, arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg != "" {
		if strings.EqualFold(arg, "reset") {
			e.th.mu.Lock()
			if session == "" {
				e.th.defaultLevel = ""
			} else {
				delete(e.th.override, session)
			}
			e.th.mu.Unlock()
			e.dropClient(session)
		} else {
			lv, err := ParseThinking(arg)
			if err != nil {
				return "", err
			}
			e.th.mu.Lock()
			if session == "" {
				e.th.defaultLevel = lv
			} else {
				if e.th.override == nil {
					e.th.override = map[string]string{}
				}
				e.th.override[session] = lv
			}
			e.th.mu.Unlock()
			e.dropClient(session)
		}
	}
	base := e.baseProvider(session)
	level, why := e.thinkingFor(session, base)
	var b strings.Builder
	fmt.Fprintf(&b, "thinking: %s (%s)\navailable: off, low, medium, high, adaptive, reset", level, why)
	if arg != "" {
		fmt.Fprintf(&b, "\napplies from the next message")
	}
	return b.String(), nil
}

// baseProvider returns the provider config without session thinking overrides,
// so thinkingFor can accurately report the source of the effective level.
func (e *Toolnexus) baseProvider(session string) Provider {
	e.smu.Lock()
	reg, ref := e.reg, e.smodel[session]
	if ref == "" {
		ref = e.defRef
	}
	e.smu.Unlock()
	if reg == nil {
		return e.provider
	}
	if res, err := reg.Resolve(ref); err == nil && res.P != nil {
		return Provider{Thinking: res.P.Thinking}
	}
	return Provider{}
}

// queryThink implements `/think [off|low|medium|high|adaptive|reset]`.
func queryThink(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	return e.SetThinking(session, arg)
}
