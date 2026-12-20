package server

// Phase 2 — karyad HTTP endpoints for persistent session threads.
//
// All 6 verbs delegate directly to Toolnexus.ExecThreadOp (transport-neutral).
// Authentication uses the server's existing bearer token (constant-time compare);
// no new bypass is introduced.

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/muthuishere/karya/core/wire"
)

// HTTPHandler returns an authenticated http.Handler serving thread endpoints:
//
//	GET  /v1/sessions/{session}/threads
//	POST /v1/sessions/{session}/threads
//	GET  /v1/sessions/{session}/threads/{tid}
//	POST /v1/sessions/{session}/threads/{tid}/messages
//	POST /v1/sessions/{session}/threads/{tid}/interrupt
//	POST /v1/sessions/{session}/threads/{tid}/archive
//	GET  /v1/sessions/{session}/threads/{tid}/events   (SSE stream filtered by ThreadID)
func (s *Server) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkBearer(r) {
			writeHTTPJSON(w, http.StatusUnauthorized, ThreadOpResponse{OK: false, Error: "unauthorized"})
			return
		}
		e, ok := s.engineReady().(*Toolnexus)
		if !ok {
			writeHTTPJSON(w, http.StatusServiceUnavailable, ThreadOpResponse{OK: false, Error: "engine not ready"})
			return
		}
		e.BindThreadEvents(s)

		// Expect /v1/sessions/<session>/threads[/{tid}[/{action}]]
		rest, ok := strings.CutPrefix(r.URL.Path, "/v1/sessions/")
		if !ok {
			writeHTTPJSON(w, http.StatusNotFound, ThreadOpResponse{OK: false, Error: "not found"})
			return
		}
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) < 2 || parts[1] != "threads" {
			writeHTTPJSON(w, http.StatusNotFound, ThreadOpResponse{OK: false, Error: "not found"})
			return
		}
		session := parts[0]
		if !validID(session) {
			writeHTTPJSON(w, http.StatusBadRequest, ThreadOpResponse{OK: false, Error: "invalid session id"})
			return
		}

		// Collection: /v1/sessions/{session}/threads
		if len(parts) == 2 {
			switch r.Method {
			case http.MethodGet:
				includeArchived := r.URL.Query().Get("include_archived") != "false"
				resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{
					Op:   "list",
					Args: map[string]any{"include_archived": includeArchived},
				})
				writeThreadResp(w, resp)
			case http.MethodPost:
				var args map[string]any
				if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
					writeHTTPJSON(w, http.StatusBadRequest, ThreadOpResponse{OK: false, Error: "invalid JSON body: " + err.Error()})
					return
				}
				mode, _ := args["mode"].(string)
				resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{Op: "spawn", Args: args, Mode: mode})
				writeThreadResp(w, resp)
			default:
				writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
			}
			return
		}

		tid := parts[2]
		// Item: /v1/sessions/{session}/threads/{tid}
		if len(parts) == 3 {
			if r.Method != http.MethodGet {
				writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
				return
			}
			args := map[string]any{"thread": tid}
			if tailStr := r.URL.Query().Get("tail"); tailStr != "" {
				if n, err := strconv.Atoi(tailStr); err == nil {
					args["tail"] = n
				}
			}
			resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{Op: "read", Args: args})
			writeThreadResp(w, resp)
			return
		}

		// Item action: /v1/sessions/{session}/threads/{tid}/{action}
		if len(parts) == 4 {
			action := parts[3]
			switch action {
			case "events":
				if r.Method != http.MethodGet {
					writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
					return
				}
				s.serveThreadEventsSSE(w, r, session, tid)
				return
			case "messages":
				if r.Method != http.MethodPost {
					writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
					return
				}
				var args map[string]any
				if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
					writeHTTPJSON(w, http.StatusBadRequest, ThreadOpResponse{OK: false, Error: "invalid JSON body: " + err.Error()})
					return
				}
				if args == nil {
					args = map[string]any{}
				}
				args["thread"] = tid
				mode, _ := args["mode"].(string)
				resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{Op: "send", Args: args, Mode: mode})
				writeThreadResp(w, resp)
				return
			case "interrupt", "stop":
				if r.Method != http.MethodPost {
					writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
					return
				}
				resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{Op: "interrupt", Args: map[string]any{"thread": tid}})
				writeThreadResp(w, resp)
				return
			case "archive":
				if r.Method != http.MethodPost {
					writeHTTPJSON(w, http.StatusMethodNotAllowed, ThreadOpResponse{OK: false, Error: "method not allowed"})
					return
				}
				resp := e.ExecThreadOp(r.Context(), s, session, ThreadOpRequest{Op: "archive", Args: map[string]any{"thread": tid}})
				writeThreadResp(w, resp)
				return
			}
		}

		writeHTTPJSON(w, http.StatusNotFound, ThreadOpResponse{OK: false, Error: "not found"})
	})
}

func (s *Server) checkBearer(r *http.Request) bool {
	if s.Token == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.Token)) == 1
}

func (s *Server) serveThreadEventsSSE(w http.ResponseWriter, r *http.Request, session, tid string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)

	ss := s.sessionFor(session)
	ss.mu.Lock()
	var buf []wire.Frame
	for _, b := range ss.buf {
		if b.ThreadID == tid {
			buf = append(buf, b)
		}
	}
	ss.mu.Unlock()

	for _, f := range buf {
		b, _ := json.Marshal(f)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	if flusher != nil {
		flusher.Flush()
	}
}

func writeThreadResp(w http.ResponseWriter, resp ThreadOpResponse) {
	status := http.StatusOK
	if !resp.OK {
		status = http.StatusBadRequest
		if strings.Contains(strings.ToLower(resp.Error), "not found") || strings.Contains(strings.ToLower(resp.Error), "unknown thread") {
			status = http.StatusNotFound
		}
	}
	writeHTTPJSON(w, status, resp)
}

func writeHTTPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
