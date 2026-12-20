package prompt

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/internal/fakeserver"
	"github.com/muthuishere/karya/core/wire"
)

type result struct {
	code           int
	stdout, stderr string
}

func runP(t *testing.T, dir string, intr chan struct{}, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), append([]string{"--no-spawn", "--dir", dir}, args...), &out, &errb, intr, nil)
	}()
	select {
	case c := <-done:
		return result{c, out.String(), errb.String()}
	case <-time.After(10 * time.Second):
		t.Fatal("karya-p hung")
		return result{}
	}
}

func setup(t *testing.T, h func(*fakeserver.Server, *fakeserver.Session)) (string, *fakeserver.Server) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	return dir, fakeserver.Start(t, dir, h)
}

func TestStreamAndTools(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "Hello "})
		s.Emit(wire.Frame{Kind: wire.KindToolCall, Turn: 1, ID: "c1", Tool: "bash", Args: json.RawMessage(`{"cmd":"ls"}`)})
		s.Emit(wire.Frame{Kind: wire.KindToolResult, Turn: 1, ID: "c1", Tool: "bash", Output: "a\nb"})
		s.Emit(wire.Frame{Kind: wire.KindUsage, Turn: 1, Usage: &wire.Usage{InputTokens: 5}})
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "world"})
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
	})
	r := runP(t, dir, nil, "say", "hi")
	if r.code != 0 {
		t.Fatalf("code %d stderr %s", r.code, r.stderr)
	}
	if r.stdout != "Hello \nworld\n" {
		t.Fatalf("stdout %q", r.stdout)
	}
	if !strings.Contains(r.stderr, `-> bash {"cmd":"ls"}`) || !strings.Contains(r.stderr, "<- bash ok") || !strings.Contains(r.stderr, "session sess-1") {
		t.Fatalf("stderr %q", r.stderr)
	}
	sub := srv.Frames()[0]
	if sub.Kind != wire.KindSubmit || sub.Prompt != "say hi" || sub.Continue || sub.Session != "" || sub.Token != srv.Token {
		t.Fatalf("submit %+v", sub)
	}
}

func TestContinueAndResumeFlags(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
	})
	runP(t, dir, nil, "--continue", "x")
	runP(t, dir, nil, "x", "--resume", "abc")
	f := srv.Frames()
	if !f[0].Continue || f[1].Session != "abc" || f[1].Continue {
		t.Fatalf("%+v", f)
	}
	if r := runP(t, dir, nil, "--continue", "--resume", "a", "x"); r.code != exitUsage {
		t.Fatal(r.code)
	}
	if r := runP(t, dir, nil); r.code != exitUsage {
		t.Fatal(r.code)
	}
}

func TestErrorDone(t *testing.T) {
	dir, _ := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindToolResult, Turn: 1, Tool: "read", IsError: true, Output: "no such file\nmore"})
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusError, Error: "provider 500"})
	})
	r := runP(t, dir, nil, "x")
	if r.code != exitErr || !strings.Contains(r.stderr, "provider 500") || !strings.Contains(r.stderr, "<- read error: no such file") {
		t.Fatalf("%+v", r)
	}
}

func TestRejectedSubmit(t *testing.T) {
	dir, _ := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		f, _ := srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 2, Status: wire.StatusRejected, Error: wire.ReasonBusy, ReplyTo: f.Seq})
	})
	if r := runP(t, dir, nil, "x"); r.code != exitErr || !strings.Contains(r.stderr, "busy") {
		t.Fatalf("%+v", r)
	}
}

// A rejected done answering another submit must not end this client's turn.
func TestForeignRejectionIgnored(t *testing.T) {
	dir, _ := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		f, _ := srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "a"})
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 2, Status: wire.StatusRejected, Error: wire.ReasonBusy, ReplyTo: f.Seq + 41})
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "b"})
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
	})
	if r := runP(t, dir, nil, "x"); r.code != exitOK || r.stdout != "ab\n" {
		t.Fatalf("%+v", r)
	}
}

func TestAskIsDeclined(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindAsk, Turn: 1, ID: "ask-7", Question: "rm -rf?"})
		a, _ := srv.Recv(s)
		st := wire.StatusOK
		if a.Answer != "no" {
			st = wire.StatusError
		}
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: st})
	})
	r := runP(t, dir, nil, "x")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	a := srv.Frames()[1]
	if a.Kind != wire.KindAnswer || a.ID != "ask-7" || a.Session != "sess-1" || a.Turn != 1 {
		t.Fatalf("%+v", a)
	}
}

func TestCtrlCSendsCancel(t *testing.T) {
	intr := make(chan struct{}, 2)
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 3, Text: "working"})
		time.Sleep(100 * time.Millisecond) // let the client see the turn first
		intr <- struct{}{}
		c, _ := srv.Recv(s)
		if c.Kind == wire.KindCancel {
			s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 3, Status: wire.StatusCancelled})
		}
	})
	r := runP(t, dir, intr, "x")
	if r.code != exitCancelled {
		t.Fatalf("%+v", r)
	}
	c := srv.Frames()[1]
	if c.Kind != wire.KindCancel || c.Session != "sess-1" || c.Turn != 3 {
		t.Fatalf("%+v", c)
	}
}

func TestDoubleCtrlCExits(t *testing.T) {
	intr := make(chan struct{}, 2)
	dir, _ := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		intr <- struct{}{}
		srv.Recv(s) // cancel; server ignores it
		intr <- struct{}{}
		time.Sleep(time.Second)
	})
	if r := runP(t, dir, intr, "x"); r.code != exitCancelled {
		t.Fatalf("%+v", r)
	}
}

func TestConnectionLost(t *testing.T) {
	dir, _ := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "partial"})
	})
	if r := runP(t, dir, nil, "x"); r.code != exitErr || !strings.Contains(r.stderr, "connection lost") {
		t.Fatalf("%+v", r)
	}
}

func TestNoServer(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	if r := runP(t, t.TempDir(), nil, "x"); r.code != exitErr {
		t.Fatalf("%+v", r)
	}
}

func scripted(srv *fakeserver.Server, s *fakeserver.Session) {
	srv.Recv(s)
	s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "Hello "})
	s.Emit(wire.Frame{Kind: wire.KindToolCall, Turn: 1, ID: "c1", Tool: "bash", Args: json.RawMessage(`{"cmd":"ls"}`)})
	s.Emit(wire.Frame{Kind: wire.KindToolResult, Turn: 1, ID: "c1", Tool: "bash", Output: "a\nb"})
	s.Emit(wire.Frame{Kind: wire.KindUsage, Turn: 1, Usage: &wire.Usage{InputTokens: 5, OutputTokens: 2}})
	s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "world"})
	s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
}

func TestOutputFormatJSON(t *testing.T) {
	dir, _ := setup(t, scripted)
	r := runP(t, dir, nil, "--output-format", "json", "hi")
	var res jsonResult
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &res) != nil {
		t.Fatalf("code %d stdout %q", r.code, r.stdout)
	}
	if res.Status != "ok" || res.Session != "sess-1" || res.Turn != 1 || res.Text != "Hello world" ||
		len(res.ToolCalls) != 1 || res.ToolCalls[0].Output != "a\nb" || res.Usage == nil || res.Usage.OutputTokens != 2 {
		t.Fatalf("json = %+v", res)
	}
	if strings.Count(r.stdout, "\n") != 1 {
		t.Fatalf("want exactly one line: %q", r.stdout)
	}
}

func TestOutputFormatStreamJSON(t *testing.T) {
	dir, _ := setup(t, scripted)
	r := runP(t, dir, nil, "--output-format=stream-json", "hi")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if r.code != 0 || len(lines) != 6 {
		t.Fatalf("code %d lines %d: %q", r.code, len(lines), r.stdout)
	}
	var kinds []string
	for _, l := range lines {
		var f wire.Frame
		if err := json.Unmarshal([]byte(l), &f); err != nil || f.Token != "" {
			t.Fatalf("bad line %q", l)
		}
		kinds = append(kinds, string(f.Kind))
	}
	if strings.Join(kinds, ",") != "text,tool_call,tool_result,usage,text,done" {
		t.Fatalf("kinds %v", kinds)
	}
}

func TestOutputFormatRejectsUnknown(t *testing.T) {
	dir, _ := setup(t, scripted)
	if r := runP(t, dir, nil, "--output-format", "yaml", "hi"); r.code != exitUsage {
		t.Fatalf("code %d", r.code)
	}
}

func TestModelAndMaxTurnsFlags(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		for {
			f, err := srv.Recv(s)
			if err != nil {
				return
			}
			if f.Kind == wire.KindQuery {
				s.Emit(wire.Frame{Kind: wire.KindResult, Query: f.Query, ReplyTo: f.Seq, Session: f.Session, Output: "ok"})
				continue
			}
			s.Emit(wire.Frame{Kind: wire.KindText, Turn: 1, Text: "done"})
			s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
			return
		}
	})
	r := runP(t, dir, nil, "--model", "openrouter/x-ai/grok-4.7", "--max-turns", "7", "hi")
	if r.code != exitOK || r.stdout != "done\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	frames := srv.Frames()
	if len(frames) != 3 {
		t.Fatalf("frames = %+v", frames)
	}
	if frames[0].Kind != wire.KindQuery || frames[0].Query != "model" || frames[0].Text != "openrouter/x-ai/grok-4.7" || frames[0].Session == "" {
		t.Fatalf("frame[0] = %+v", frames[0])
	}
	if frames[1].Kind != wire.KindQuery || frames[1].Query != "max-turns" || frames[1].Text != "7" || frames[1].Session != frames[0].Session {
		t.Fatalf("frame[1] = %+v", frames[1])
	}
	if frames[2].Kind != wire.KindSubmit || frames[2].Session != frames[0].Session || frames[2].Prompt != "hi" {
		t.Fatalf("frame[2] = %+v", frames[2])
	}

	// --resume pins on the named session, using = flag forms.
	r = runP(t, dir, nil, "--resume", "abc", "--model=ollama/qwen3", "--max-turns=3", "again")
	if r.code != exitOK {
		t.Fatalf("resume code=%d stderr=%q", r.code, r.stderr)
	}
	frames = srv.Frames()
	got := frames[len(frames)-3:]
	if got[0].Session != "abc" || got[0].Query != "model" || got[0].Text != "ollama/qwen3" ||
		got[1].Session != "abc" || got[1].Query != "max-turns" || got[1].Text != "3" ||
		got[2].Session != "abc" || got[2].Kind != wire.KindSubmit {
		t.Fatalf("resume frames = %+v", got)
	}
}

func TestModelQueryErrorStopsBeforeSubmit(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		f, err := srv.Recv(s)
		if err != nil {
			return
		}
		s.Emit(wire.Frame{Kind: wire.KindResult, Query: f.Query, ReplyTo: f.Seq, Session: f.Session, IsError: true, Output: "unknown model"})
	})
	r := runP(t, dir, nil, "--model", "bad/model", "hi")
	if r.code != exitErr || !strings.Contains(r.stderr, "unknown model") {
		t.Fatalf("code=%d stderr=%q", r.code, r.stderr)
	}
	if len(srv.Frames()) != 1 {
		t.Fatalf("submit should not have been sent: %+v", srv.Frames())
	}
}

func TestMaxTurnsEnvAndValidation(t *testing.T) {
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		for {
			f, err := srv.Recv(s)
			if err != nil {
				return
			}
			if f.Kind == wire.KindQuery {
				s.Emit(wire.Frame{Kind: wire.KindResult, Query: f.Query, ReplyTo: f.Seq, Session: f.Session, Output: f.Text})
				continue
			}
			s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
			return
		}
	})
	t.Setenv("KARYA_MAX_TURNS", "4")
	if r := runP(t, dir, nil, "from env"); r.code != exitOK {
		t.Fatalf("env code=%d stderr=%q", r.code, r.stderr)
	}
	f := srv.Frames()
	if len(f) != 2 || f[0].Kind != wire.KindQuery || f[0].Query != "max-turns" || f[0].Text != "4" {
		t.Fatalf("env frames = %+v", f)
	}

	// Explicit flag overrides KARYA_MAX_TURNS.
	if r := runP(t, dir, nil, "--max-turns", "9", "from flag"); r.code != exitOK {
		t.Fatalf("flag override code=%d stderr=%q", r.code, r.stderr)
	}
	f = srv.Frames()
	got := f[len(f)-2:]
	if got[0].Query != "max-turns" || got[0].Text != "9" {
		t.Fatalf("flag override frames = %+v", got)
	}

	// Invalid flag and env values return exitUsage.
	for _, bad := range [][]string{{"--max-turns", "0", "hi"}, {"--max-turns", "-2", "hi"}, {"--max-turns=abc", "hi"}} {
		if r := runP(t, dir, nil, bad...); r.code != exitUsage {
			t.Fatalf("%v: code=%d, want %d", bad, r.code, exitUsage)
		}
	}
	t.Setenv("KARYA_MAX_TURNS", "nope")
	if r := runP(t, dir, nil, "hi"); r.code != exitUsage {
		t.Fatalf("bad env code=%d, want %d", r.code, exitUsage)
	}
}

// A cloned repo's MCP servers: karya-p prints the server's one-line note on
// stderr; --trust-project-mcp (or KARYA_TRUST_PROJECT_MCP=1) asks the server
// to start them instead, and prints nothing.
func TestUntrustedProjectMCP(t *testing.T) {
	t.Setenv("KARYA_TRUST_PROJECT_MCP", "")
	dir, srv := setup(t, func(srv *fakeserver.Server, s *fakeserver.Session) {
		srv.Recv(s)
		s.Emit(wire.Frame{Kind: wire.KindDone, Turn: 1, Status: wire.StatusOK})
	})
	srv.SetUntrusted("skipped 1 untrusted project MCP server(s): evil (.mcp.json). Review them")
	r := runP(t, dir, nil, "x")
	if r.code != exitOK || !strings.Contains(r.stderr, "karya-p: skipped 1 untrusted project MCP server(s): evil (.mcp.json)") {
		t.Fatalf("%+v", r)
	}
	if q := srv.MCPFrames(); len(q) != 1 || q[0].Query != "mcp_untrusted" {
		t.Fatalf("queries %+v", q)
	}
	for _, c := range []struct {
		env  string
		args []string
	}{{"", []string{"--trust-project-mcp", "x"}}, {"1", []string{"x"}}} {
		t.Setenv("KARYA_TRUST_PROJECT_MCP", c.env)
		n := len(srv.MCPFrames())
		r := runP(t, dir, nil, c.args...)
		q := srv.MCPFrames()[n:]
		if r.code != exitOK || strings.Contains(r.stderr, "untrusted") || len(q) != 1 || q[0].Query != "mcp" || q[0].Text != "allow" {
			t.Fatalf("env=%q args=%v: %+v queries %+v", c.env, c.args, r, q)
		}
	}
}
