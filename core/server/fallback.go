package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/wire"
)

// errStuck stops a turn whose model repeats itself (see stuckTracker).
var errStuck = errors.New("model is stuck: it repeated the same step")

// failureCause names why a turn failed, for the model fallback: credit, auth,
// rate, overload, network, stuck; "" = no switch (cancels, timeouts, context
// overflow and every other error stay as they are).
func failureCause(err error) string {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ""
	}
	if errors.Is(err, errStuck) {
		return "stuck"
	}
	var pe *tn.ProviderError
	if errors.As(err, &pe) {
		if tn.IsContextOverflow(pe.Status, pe.Body) {
			return ""
		}
		body := strings.ToLower(pe.Body)
		switch pe.Status {
		case 402:
			return "credit"
		case 401:
			return "auth"
		case 403:
			for _, w := range []string{"credit", "balance", "quota", "billing"} {
				if strings.Contains(body, w) {
					return "credit"
				}
			}
			return "auth"
		case 429:
			return "rate"
		case 500, 502, 503, 529:
			return "overload"
		}
		return ""
	}
	var ne net.Error
	var ue *url.Error
	if errors.As(err, &ne) || errors.As(err, &ue) {
		return "network"
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "connection refused") || strings.Contains(s, "no such host") {
		return "network"
	}
	return ""
}

// stuckTracker counts consecutive rounds that repeat the previous round's
// tool calls (by name and arguments), or that have no tool call and no text.
type stuckTracker struct {
	mu   sync.Mutex
	last string
	n    int
}

func (st *stuckTracker) reset() { st.mu.Lock(); st.last, st.n = "", 0; st.mu.Unlock() }

// round records one finished round and returns how many in a row look alike.
func (st *stuckTracker) round(sig string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	if sig != "" && sig == st.last {
		st.n++
	} else {
		st.last, st.n = sig, 1
	}
	return st.n
}

// roundSig is the signature of the round's last assistant message: its tool
// calls' names and arguments (ids differ every time), or "empty" with no
// calls and no text. "" = a round that does not count (plain text, say).
func roundSig(messages []any, text string) string {
	var calls []string
	for i := len(messages) - 1; i >= 0; i-- {
		m, ok := messages[i].(map[string]any)
		if !ok || m["role"] != "assistant" {
			continue
		}
		if tcs, ok := m["tool_calls"].([]any); ok { // OpenAI style
			for _, tc := range tcs {
				if c, ok := tc.(map[string]any); ok {
					f, _ := c["function"].(map[string]any)
					calls = append(calls, strVal(f["name"])+" "+strVal(f["arguments"]))
				}
			}
		}
		if blocks, ok := m["content"].([]any); ok { // Anthropic style
			for _, b := range blocks {
				if c, ok := b.(map[string]any); ok && c["type"] == "tool_use" {
					in, _ := json.Marshal(c["input"])
					calls = append(calls, strVal(c["name"])+" "+string(in))
				}
			}
		}
		break
	}
	if len(calls) > 0 {
		return strings.Join(calls, "\n")
	}
	if strings.TrimSpace(text) == "" {
		return "empty"
	}
	return ""
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// driveFallback runs the turn and, when the model fails for a cause the user
// listed in fallback.on, moves the session to the next model and continues:
// the work done stays in history, and the prompt gets a one-line note. At most
// one switch per listed model; a rate limit with no model left waits for the
// reset once (fallback.resume_after_rate_limit).
func (s *Server) driveFallback(ss *session, t *turn, prompt, mode string) (string, string) {
	status, msg, runErr := s.driveOnce(ss, t, prompt, mode)
	defer func() {
		if sf, ok := s.engine.(interface {
			StopFailure(context.Context, string, TurnHooks, error)
		}); ok && runErr != nil && t.ctx.Err() == nil {
			sf.StopFailure(t.ctx, ss.id, TurnHooks{Mode: mode, Host: &Host{S: s, Session: ss.id, Mode: mode}}, runErr)
		}
	}()
	fe, ok := s.engine.(fallbackEngine)
	if !ok || runErr == nil || t.ctx.Err() != nil {
		return status, msg
	}
	cfg := fe.fallbackConfig()
	if !cfg.Active() {
		return status, msg
	}
	cur := fe.ModelFor(ss.id)
	tried := map[string]bool{cur: true}
	resumed := false
	for i := 0; i <= len(cfg.Models) && runErr != nil && t.ctx.Err() == nil; i++ {
		cause := failureCause(runErr)
		if cause == "" || !cfg.Has(cause) {
			break
		}
		if next := fe.nextFallback(ss.id, tried); next != "" {
			s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: fmt.Sprintf("%s failed (%s): switching to %s", cur, cause, next)})
			if _, err := fe.SetSessionModel(ss.id, next); err != nil {
				break
			}
			tried[next], cur = true, next
		} else if cause == "rate" && cfg.ResumeAfterRateLimit && !resumed {
			resumed = true
			if !s.waitRetry(ss, t, retryWait(runErr, time.Now())) {
				break
			}
		} else {
			break
		}
		prompt += fmt.Sprintf("\n\n[the previous model failed (%s); continue the task]", cause)
		status, msg, runErr = s.driveOnce(ss, t, prompt, mode)
	}
	return status, msg
}

// waitRetry sleeps d for a rate limit, ending early on /retry. False = the
// turn was cancelled meanwhile.
func (s *Server) waitRetry(ss *session, t *turn, d time.Duration) bool {
	ss.mu.Lock()
	if ss.retry == nil {
		ss.retry = make(chan struct{}, 1)
	}
	ch := ss.retry
	ss.mu.Unlock()
	select { // an old /retry must not skip this wait
	case <-ch:
	default:
	}
	s.emit(ss, wire.Frame{Kind: wire.KindNotice, Turn: t.no, Text: fmt.Sprintf("rate limited; retrying at %s (Esc to cancel, /retry to retry now)", time.Now().Add(d).Format("15:04"))})
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return true
	case <-ch:
		return true
	case <-t.ctx.Done():
		return false
	}
}

// queryRetry is /retry: ends a rate-limit wait now.
func queryRetry(s *Server, _ context.Context, session, _ string) (string, error) {
	s.mu.Lock()
	ss := s.sessions[session]
	s.mu.Unlock()
	if ss == nil {
		return "", fmt.Errorf("no such session")
	}
	ss.mu.Lock()
	ch := ss.retry
	ss.mu.Unlock()
	if ch == nil {
		return "nothing is waiting", nil
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return "retrying now", nil
}

// fallbackEngine is what the server needs from an engine to switch models.
type fallbackEngine interface {
	fallbackConfig() providers.Fallback
	ModelFor(session string) string
	nextFallback(session string, tried map[string]bool) string
	SetSessionModel(session, ref string) (string, error)
}

// noteBadModel counts a failure that was the model's own (stuck, Code Mode
// gave up): nextFallback prefers models with fewer.
func (e *Toolnexus) noteBadModel(ref string) {
	if ref == "" {
		return
	}
	e.badMu.Lock()
	if e.bad == nil {
		e.bad = map[string]int{}
	}
	e.bad[ref]++
	e.badMu.Unlock()
}

func (e *Toolnexus) fallbackConfig() providers.Fallback {
	if os.Getenv("KARYA_FALLBACK") == "off" {
		return providers.Fallback{}
	}
	reg, _ := e.regState()
	if reg == nil {
		return providers.Fallback{}
	}
	return reg.Fallback
}

// nextFallback is the first listed model that this turn has not tried and
// that resolves in the registry ("" = none left).
func (e *Toolnexus) nextFallback(session string, tried map[string]bool) string {
	reg, _ := e.regState()
	if reg == nil {
		return ""
	}
	best, bestN := "", 0
	e.badMu.Lock()
	defer e.badMu.Unlock()
	for _, ref := range reg.Fallback.Models {
		res, err := reg.Resolve(ref)
		if err != nil {
			continue
		}
		if r := res.Ref(); !tried[r] && !tried[ref] && (best == "" || e.bad[r] < bestN) {
			best, bestN = r, e.bad[r] // list order breaks ties; a model that keeps failing ranks down
		}
	}
	return best
}

// retryWait is how long a rate limit asks to wait: Retry-After as seconds or
// an HTTP date; 60 s without one, never more than 15 minutes.
func retryWait(err error, now time.Time) time.Duration {
	d := 60 * time.Second
	var pe *tn.ProviderError
	if errors.As(err, &pe) && pe.RetryAfter != "" {
		if n, e := strconv.Atoi(strings.TrimSpace(pe.RetryAfter)); e == nil && n >= 0 {
			d = time.Duration(n) * time.Second
		} else if t, e := http.ParseTime(pe.RetryAfter); e == nil {
			d = t.Sub(now)
		}
	}
	if d < 0 {
		d = 0
	}
	if d > 15*time.Minute {
		d = 15 * time.Minute
	}
	return d
}
