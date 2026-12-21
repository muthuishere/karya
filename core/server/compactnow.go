package server

import (
	"context"
	"errors"
	"fmt"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
)

// CompactResult is what a manual compaction did.
type CompactResult struct {
	MessagesBefore, MessagesAfter int
	TokensBefore, TokensAfter     int
	Images                        int // Compaction.Images
}

// errNothingToCompact is Compact's answer for a history with nothing older
// than the newest exchange, or a summary that is not smaller than what it
// replaces.
var errNothingToCompact = errors.New("compact: nothing to compact (the history is already as short as a summary would make it)")

// Compact folds the session's stored history into a summary now, with the
// same compactor and summary call a turn uses when the context is full. The
// newest prompt and what followed it stay verbatim; with a single prompt, the
// work after it is summarized. instructions is added to the summary request.
// The caller makes sure no turn is running.
func (e *Toolnexus) Compact(ctx context.Context, session, instructions string) (CompactResult, error) {
	p, err := e.ProviderFor(session)
	if err != nil {
		return CompactResult{}, err
	}
	if len(p.ACP) > 0 || len(p.Exec) > 0 {
		return CompactResult{}, fmt.Errorf("compact needs an API model; this session runs %s (the agent owns its history)", p.label())
	}
	hist, err := e.store.Get(session)
	if err != nil {
		return CompactResult{}, err
	}
	if len(hist) == 0 {
		return CompactResult{}, errors.New("compact: this session has no messages yet")
	}
	var done *agents.CompactInfo
	ov, err := agents.Compactor(agents.CompactorOptions{
		// MaxTokens 0 compacts whatever the size; the tail kept is the newest prompt on.
		Summarize: func(older []any) (string, error) {
			return e.summarizeTriggered(ctx, session, p, "manual", instructions, older)
		},
		OnCompact:   func(_ context.Context, ci agents.CompactInfo) { done = &ci },
		CountTokens: estimateTokens,
	})(ctx, tn.BeforeLLMEvent{Messages: hist})
	if err != nil {
		return CompactResult{}, fmt.Errorf("compact: summary failed, history unchanged: %w", err)
	}
	if ov == nil || done == nil || done.TokensAfter >= done.TokensBefore {
		return CompactResult{}, errNothingToCompact
	}
	// The session log keeps every message; only the active context shrinks.
	if err := e.store.Save(session, ov.Messages); err != nil {
		return CompactResult{}, fmt.Errorf("compact: save: %w", err)
	}
	e.anchors.set(session, anchor{}) // it described the folded prefix
	e.lastCtx.Delete(session)
	e.cmu.Lock() // the client rebuilds from the store on the next turn
	if sc := e.clients[session]; sc != nil {
		sc.close()
		delete(e.clients, session)
	}
	e.cmu.Unlock()
	e.postCompactTriggered(ctx, session, p, "manual", Compaction{TokensBefore: done.TokensBefore, TokensAfter: done.TokensAfter, Summary: done.Summary})
	return CompactResult{MessagesBefore: len(hist), MessagesAfter: len(ov.Messages), TokensBefore: done.TokensBefore, TokensAfter: done.TokensAfter,
		Images: e.promptImages(session, hist) - e.promptImages(session, ov.Messages)}, nil
}

// queryCompact is /compact [what to keep]: summarize the session's history now.
func queryCompact(s *Server, ctx context.Context, session, arg string) (string, error) {
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	if session == "" {
		return "", errors.New("no session yet: nothing to compact")
	}
	if ss := s.lookup(session); ss != nil {
		ss.mu.Lock()
		running := ss.active != nil
		ss.mu.Unlock()
		if running {
			return "", errors.New("compact: a turn is running; wait for it or cancel it first (esc)")
		}
	}
	res, err := e.Compact(ctx, session, arg)
	if err != nil {
		return "", err
	}
	out := fmt.Sprintf("compacted: %d messages → %d, about %d tokens → %d. The session log keeps every message.",
		res.MessagesBefore, res.MessagesAfter, res.TokensBefore, res.TokensAfter)
	if s := (Compaction{Images: res.Images}).imageNote(); s != "" {
		out += " " + s
	}
	return out, nil
}
