package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/wire"
)

func TestStopFailureErrorType(t *testing.T) {
	for status, want := range map[int]string{400: "invalid_request", 401: "auth", 403: "auth", 402: "auth", 429: "rate_limit", 529: "overloaded", 503: "overloaded", 500: "other"} {
		if got := stopFailureType(&tn.ProviderError{Status: status}); got != want {
			t.Errorf("%d: %s, want %s", status, got, want)
		}
	}
	if got := stopFailureType(fmt.Errorf("plain")); got != "other" {
		t.Errorf("plain error: %s", got)
	}
}

// A provider 400 ends the turn in an error and runs the StopFailure hook once,
// with the error type and a message that does not carry the provider key.
func TestStopFailureHookRunsOnProviderRejection(t *testing.T) {
	out := filepath.Join(t.TempDir(), "stopfailure.log")
	withHooks(t, `{"hooks":{"StopFailure":[{"hooks":[`+hookCmd(`cat >> `+out, "")+`]}]}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"messages.0: use the top-level system parameter"}}`, 400)
	}))
	t.Cleanup(srv.Close)
	e, _, _ := newEngine(t, Provider{BaseURL: srv.URL, Style: tn.StyleAnthropic, Model: "claude-test", KeyValue: "fake-local-key"})
	ch, err := e.Stream(t.Context(), "s1", "hi", TurnHooks{Mode: ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	var failure error
	for ev := range ch {
		if ev.Type == "error" {
			failure = ev.Err
		}
	}
	if failure == nil {
		t.Fatal("the 400 did not end the turn in an error")
	}
	e.StopFailure(t.Context(), "s1", TurnHooks{Mode: ModeBypass}, failure)
	b, _ := os.ReadFile(out)
	got := string(b)
	if strings.Count(got, `"hook_event_name":"StopFailure"`) != 1 || !strings.Contains(got, `"error_type":"invalid_request"`) || !strings.Contains(got, `"status":400`) {
		t.Fatalf("hook input: %s", got)
	}
	if strings.Contains(got, "fake-local-key") {
		t.Fatal("provider key leaked to the hook")
	}
}

// Through the server: a turn the provider rejects runs the hook once; a prompt a
// hook blocked is not an API failure and does not.
func TestServerFiresStopFailureOncePerFailedTurn(t *testing.T) {
	out := filepath.Join(t.TempDir(), "sf.log")
	withHooks(t, `{"hooks":{"StopFailure":[{"hooks":[`+hookCmd(`cat >> `+out+`; echo >> `+out, "")+`]}],`+
		`"UserPromptSubmit":[{"hooks":[`+hookCmd(`grep -q BLOCK-ME && exit 2; exit 0`, "")+`]}]}}`)
	h := start(t, reply{texts: []string{"fine"}}, reply{texts: []string{"fine"}})
	c := h.dial(t)
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "REJECT-ME please"})
	frames := c.until(wire.KindDone)
	if d := frames[len(frames)-1]; d.Status != wire.StatusError {
		t.Fatalf("turn: %+v", d)
	}
	c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "BLOCK-ME", Session: frames[0].Session})
	c.until(wire.KindDone)
	var b []byte
	for i := 0; i < 50 && !strings.Contains(string(b), "StopFailure"); i++ {
		time.Sleep(50 * time.Millisecond)
		b, _ = os.ReadFile(out)
	}
	if n := strings.Count(string(b), `"hook_event_name":"StopFailure"`); n != 1 || !strings.Contains(string(b), `"error_type":"invalid_request"`) {
		t.Fatalf("StopFailure ran %d times: %s", n, b)
	}
}
