package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

func TestFailureCause(t *testing.T) {
	pe := func(status int, body string) error {
		return fmt.Errorf("wrapped: %w", &tn.ProviderError{Status: status, Body: body})
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{pe(402, "out of credit"), "credit"},
		{pe(403, "Insufficient balance"), "credit"},
		{pe(403, "quota exceeded"), "credit"},
		{pe(403, "forbidden"), "auth"},
		{pe(401, "bad key"), "auth"},
		{pe(429, ""), "rate"},
		{pe(500, ""), "overload"},
		{pe(502, ""), "overload"},
		{pe(503, ""), "overload"},
		{pe(529, ""), "overload"},
		{pe(400, "maximum context length exceeded"), ""},
		{pe(404, ""), ""},
		{&net.OpError{Op: "dial", Err: errors.New("connection refused")}, "network"},
		{errors.New("dial tcp: lookup nope: no such host"), "network"},
		{errStuck, "stuck"},
		{fmt.Errorf("x: %w", errStuck), "stuck"},
		{context.Canceled, ""},
		{context.DeadlineExceeded, ""},
		{errors.New("boom"), ""},
		{nil, ""},
	} {
		if got := failureCause(c.err); got != c.want {
			t.Errorf("failureCause(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestRetryWait(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	w := func(ra string) time.Duration { return retryWait(&tn.ProviderError{Status: 429, RetryAfter: ra}, now) }
	if w("") != 60*time.Second || w("7") != 7*time.Second || w("99999") != 15*time.Minute {
		t.Fatalf("seconds: %v %v %v", w(""), w("7"), w("99999"))
	}
	if got := w(now.Add(30 * time.Second).Format(http.TimeFormat)); got != 30*time.Second {
		t.Fatalf("date: %v", got)
	}
}

func TestRoundSig(t *testing.T) {
	call := func(id, args string) any {
		return map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": id, "function": map[string]any{"name": "read", "arguments": args}}}}
	}
	a := roundSig([]any{call("1", "{\"p\":1}")}, "")
	b := roundSig([]any{call("2", "{\"p\":1}")}, "")
	c := roundSig([]any{call("3", "{\"p\":2}")}, "")
	if a == "" || a != b || a == c {
		t.Fatalf("sigs %q %q %q", a, b, c)
	}
	if roundSig([]any{map[string]any{"role": "assistant", "content": ""}}, "") != "empty" || roundSig(nil, "hello") != "" {
		t.Fatal("empty/text rounds")
	}
}

// fbEnv starts a server on a registry with the given providers' handlers.
type fbEnv struct {
	srv  *Server
	eng  *Toolnexus
	c    *client
	root string
}

func newFallbackEnv(t *testing.T, fb string, handlers ...http.HandlerFunc) *fbEnv {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-token-123")
	t.Setenv("HOME", t.TempDir())
	home, root := t.TempDir(), t.TempDir()
	var provs []string
	for i, h := range handlers {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		key := "FAKE_KEY"
		if i > 0 { // each provider its own
			key = fmt.Sprintf("FAKE_KEY_%d", i)
			t.Setenv(key, fmt.Sprintf("fake-token-of-p%d", i))
		}
		provs = append(provs, fmt.Sprintf(`"p%d":{"baseURL":%q,"key":"env:%s"}`, i, srv.URL+"/v1", key))
	}
	cfg := fmt.Sprintf(`{"model":"p0/m","provider":{%s},"fallback":%s}`, strings.Join(provs, ","), fb)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	eng, err := NewToolnexus(context.Background(), root, Provider{}, loader.Load(loader.Paths{Root: root, Home: home}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	h := &harness{srv: s, addr: ln.Addr().String()}
	return &fbEnv{srv: s, eng: eng, c: h.dial(t), root: root}
}

func sseText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", text)
}

// turn submits a prompt and returns the notices, the text and the done frame.
func (f *fbEnv) turn(sess, prompt string) (notices []string, text string, done wire.Frame) {
	f.c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: prompt, Session: sess, Mode: ModeBypass})
	for _, fr := range f.c.until(wire.KindDone) {
		switch fr.Kind {
		case wire.KindNotice:
			notices = append(notices, fr.Text)
		case wire.KindText:
			text += fr.Text
		}
		done = fr
	}
	return
}

func TestFallbackSwitchesOnCredit(t *testing.T) {
	var first, second atomic.Int32
	env := newFallbackEnv(t, `{"enabled":true,"models":["p1/m2"]}`,
		func(w http.ResponseWriter, r *http.Request) {
			first.Add(1)
			http.Error(w, `{"error":"out of credit"}`, 402)
		},
		func(w http.ResponseWriter, r *http.Request) { second.Add(1); sseText(w, "answer from p1") })
	notices, text, done := env.turn("", "hi")
	if done.Status != wire.StatusOK || text != "answer from p1" {
		t.Fatalf("done=%+v text=%q notices=%v", done, text, notices)
	}
	if len(notices) != 1 || notices[0] != "p0/m failed (credit): switching to p1/m2" {
		t.Fatalf("notices = %q", notices)
	}
	if got := env.eng.ModelFor(done.Session); got != "p1/m2" {
		t.Fatalf("session model = %q", got)
	}
	if envDefault(env.eng) != "p0/m" { // @last stays the user's pick
		t.Fatalf("default moved to %q", envDefault(env.eng))
	}
	// The next turn stays on the fallback model.
	if _, text, _ := env.turn(done.Session, "again"); text != "answer from p1" || first.Load() != 1 {
		t.Fatalf("second turn: %q, first provider called %d times", text, first.Load())
	}
}

func TestFallbackOffByDefaultAndEnv(t *testing.T) {
	bad := func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no credit", 402) }
	good := func(w http.ResponseWriter, r *http.Request) { sseText(w, "ok") }
	env := newFallbackEnv(t, `{"models":["p1/m2"]}`, bad, good)
	if _, _, done := env.turn("", "hi"); done.Status != wire.StatusError {
		t.Fatalf("switched without enabled: %+v", done)
	}
	t.Setenv("KARYA_FALLBACK", "off")
	env = newFallbackEnv(t, `{"enabled":true,"models":["p1/m2"]}`, bad, good)
	if _, _, done := env.turn("", "hi"); done.Status != wire.StatusError {
		t.Fatalf("switched with KARYA_FALLBACK=off: %+v", done)
	}
}

func TestFallbackAllFailReturnsLastError(t *testing.T) {
	bad := func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no credit", 402) }
	env := newFallbackEnv(t, `{"enabled":true,"models":["p1/m2"]}`, bad, bad)
	notices, _, done := env.turn("", "hi")
	if done.Status != wire.StatusError || !strings.Contains(done.Error, "402") || len(notices) != 1 {
		t.Fatalf("done=%+v notices=%v", done, notices)
	}
}

func TestFallbackRateLimitResumesOnce(t *testing.T) {
	var n atomic.Int32
	env := newFallbackEnv(t, `{"enabled":true,"on":["rate"],"resume_after_rate_limit":true}`,
		func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				w.Header().Set("x-should-retry", "false") // toolnexus must not retry; the fallback does
				w.Header().Set("Retry-After", "1")
				http.Error(w, "slow down", 429)
				return
			}
			sseText(w, "back again")
		})
	start := time.Now()
	notices, text, done := env.turn("", "hi")
	if done.Status != wire.StatusOK || text != "back again" || len(notices) == 0 || !strings.Contains(notices[len(notices)-1], "rate limited; retrying at") {
		t.Fatalf("done=%+v text=%q notices=%v", done, text, notices)
	}
	if time.Since(start) < time.Second {
		t.Fatalf("did not wait for Retry-After: %v", time.Since(start))
	}
}

func TestFallbackRetryNowEndsWait(t *testing.T) {
	var n atomic.Int32
	env := newFallbackEnv(t, `{"enabled":true,"on":["rate"],"resume_after_rate_limit":true}`,
		func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				w.Header().Set("x-should-retry", "false")
				w.Header().Set("Retry-After", "600")
				http.Error(w, "slow down", 429)
				return
			}
			sseText(w, "now")
		})
	env.c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "hi", Mode: ModeBypass})
	var sess string
	var text string
	for { // wait for the notice, then /retry
		f := env.c.recv()
		if f.Session != "" {
			sess = f.Session
		}
		if f.Kind == wire.KindNotice && strings.Contains(f.Text, "rate limited") {
			break
		}
	}
	env.c.send(wire.Frame{Kind: wire.KindQuery, Query: "retry", Session: sess})
	for _, f := range env.c.until(wire.KindDone) {
		if f.Kind == wire.KindText {
			text += f.Text
		}
	}
	if text != "now" {
		t.Fatalf("text = %q", text)
	}
}

func TestFallbackSwitchesWhenStuck(t *testing.T) {
	var calls atomic.Int32
	env := newFallbackEnv(t, `{"enabled":true,"models":["p1/m2"],"on":["stuck"],"stuck_rounds":3}`,
		func(w http.ResponseWriter, r *http.Request) { // always the same call
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c%d\",\"type\":\"function\",\"function\":{\"name\":\"glob\",\"arguments\":\"{\\\"pattern\\\":\\\"*.nothing\\\"}\"}}]}}]}\n\ndata: [DONE]\n\n", calls.Load())
		},
		func(w http.ResponseWriter, r *http.Request) { sseText(w, "finished") })
	notices, text, done := env.turn("", "find it")
	if done.Status != wire.StatusOK || text != "finished" || len(notices) != 1 || !strings.Contains(notices[0], "(stuck)") {
		t.Fatalf("done=%+v text=%q notices=%v calls=%d", done, text, notices, calls.Load())
	}
	if calls.Load() != 3 {
		t.Fatalf("stuck after %d calls, want 3", calls.Load())
	}
}

func envDefault(e *Toolnexus) string { _, d := e.regState(); return d }
