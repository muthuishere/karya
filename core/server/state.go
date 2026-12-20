package server

import (
	"context"

	"github.com/muthuishere/karya/core/wire"
)

// Session state: working while a turn runs, input_needed while a turn waits
// for the user's answer, idle otherwise. The server emits a state frame on
// every change, so a client (a terminal, a dashboard, a script reading
// stream-json) does not have to work it out from the other frames.

// stateNow is the session's state; ss.mu must be held.
func (ss *session) stateNow() string {
	if ss.state == "" {
		return wire.StateIdle
	}
	return ss.state
}

// setStateLocked records the state and emits it when it changed; ss.mu held.
func (s *Server) setStateLocked(ss *session, turn int64, state string) {
	if ss.stateNow() == state {
		return
	}
	ss.state = state
	s.emitLocked(ss, wire.Frame{Kind: wire.KindState, Turn: turn, State: state})
}

// askDone ends one ask: the turn is working again unless another ask of the
// same turn is still open, or the turn is over.
func (s *Server) askDone(ss *session, t *turn) {
	t.mu.Lock()
	open := len(t.asks)
	t.mu.Unlock()
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if open == 0 && ss.active == t && t.ctx.Err() == nil {
		s.setStateLocked(ss, t.no, wire.StateWorking)
	}
}

// inputNotifier is an engine that tells hooks the user is being waited on.
type inputNotifier interface {
	NotifyInput(ctx context.Context, session, message string)
}

func (s *Server) notifyInput(ctx context.Context, session, message string) {
	if n, ok := s.engineReady().(inputNotifier); ok {
		go n.NotifyInput(ctx, session, message)
	}
}

func init() { queries["state"] = queryState }

// queryState answers with the session's state: idle for a session that has
// not run a turn.
func queryState(s *Server, _ context.Context, session, _ string) (string, error) {
	s.mu.Lock()
	ss := s.sessions[session]
	s.mu.Unlock()
	if ss == nil {
		return wire.StateIdle, nil
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.stateNow(), nil
}
