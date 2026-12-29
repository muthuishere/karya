package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

type acpRig struct {
	t    *testing.T
	c    *client
	st   *transcript.Store
	sess string
}

// newACPRig is a server whose only model is the fake ACP agent.
func newACPRig(t *testing.T, env ...string) *acpRig {
	t.Helper()
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("HOME", t.TempDir())
	st, _ := transcript.Open(t.TempDir(), transcript.Options{Sync: transcript.SyncNone})
	exe, _ := os.Executable()
	root := t.TempDir()
	eng, err := NewToolnexus(context.Background(), root,
		Provider{ACP: []string{exe}, ACPEnv: append([]string{"KARYA_FAKE_ACP=1"}, env...), Model: "default"},
		loader.Load(loader.Paths{Root: root, Home: t.TempDir()}, nil), st)
	if err != nil {
		t.Fatal(err)
	}
	s := New("tok", TranscriptSessions(st))
	s.SetEngine(eng, nil)
	ln, _ := Listen()
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(5 * time.Second); eng.Close(); st.Close() })
	return &acpRig{t: t, c: (&harness{srv: s, addr: ln.Addr().String()}).dial(t), st: st}
}

func (r *acpRig) submit(prompt string) {
	r.c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: prompt, Session: r.sess, Mode: ModeBypass})
}

// finish reads to the turn's done frame.
func (r *acpRig) finish() (text string, notices []string, done wire.Frame) {
	for _, f := range r.c.until(wire.KindDone) {
		switch f.Kind {
		case wire.KindText:
			text += f.Text
		case wire.KindNotice:
			notices = append(notices, f.Text)
		}
		done = f
	}
	r.sess = done.Session
	return
}

func (r *acpRig) turn(prompt string) (string, wire.Frame) {
	r.submit(prompt)
	text, _, done := r.finish()
	return text, done
}

// lastSaved is the newest message of the saved session.
func (r *acpRig) lastSaved() (role, content string) {
	r.t.Helper()
	hist, err := r.st.Get(r.sess)
	if err != nil || len(hist) == 0 {
		r.t.Fatal(err, "no history")
	}
	b, _ := json.Marshal(hist[len(hist)-1])
	var m struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	json.Unmarshal(b, &m)
	return m.Role, fmt.Sprint(m.Content)
}

func (r *acpRig) wantRecord(marker ...string) {
	r.t.Helper()
	role, content := r.lastSaved()
	for _, w := range append([]string{"partial answer", "edit notes.txt", "notes.txt", "wrote 3 lines", "run tests"}, marker...) {
		if role != "assistant" || !strings.Contains(content, w) {
			r.t.Fatalf("saved %s message lacks %q:\n%s", role, w, content)
		}
	}
}

func pidOf(text string) string { p, _, _ := strings.Cut(text, " "); return p }

// A turn the agent failed keeps its text and tool calls, and the next prompt
// works: it goes to a fresh agent, with the failed turn in its context.
func TestACPFailedTurnKeepsWork(t *testing.T) {
	r := newACPRig(t)
	if _, done := r.turn("WORKFAIL please"); done.Status != wire.StatusError || !strings.Contains(done.Error, "Failed query") {
		t.Fatalf("done = %+v", done)
	}
	r.wantRecord("this turn failed", "Failed query")
	text, done := r.turn("HISTORY")
	if done.Status != wire.StatusOK || !strings.Contains(text, "carried=true") {
		t.Fatalf("next turn = %q %+v", text, done)
	}
}

// A cancel the agent never acknowledges must not leave it running the prompt.
func TestACPCancelNotAcknowledged(t *testing.T) {
	r := newACPRig(t)
	r.submit("HANG")
	r.c.until(wire.KindToolCall)
	r.c.send(wire.Frame{Kind: wire.KindCancel})
	if _, _, done := r.finish(); done.Status != wire.StatusCancelled {
		t.Fatalf("done = %+v", done)
	}
	r.wantRecord("interrupted")
	if text, done := r.turn("HISTORY"); done.Status != wire.StatusOK || !strings.Contains(text, "carried=true") {
		t.Fatalf("next turn = %q %+v", text, done)
	}
}

// An agent that ends the cancelled prompt stays running.
func TestACPCancelAcknowledgedKeepsAgent(t *testing.T) {
	r := newACPRig(t)
	before, _ := r.turn("PID")
	r.submit("CANCELOK")
	r.c.until(wire.KindToolCall)
	r.c.send(wire.Frame{Kind: wire.KindCancel, Session: r.sess})
	r.finish()
	r.wantRecord("interrupted")
	after, done := r.turn("PID")
	if done.Status != wire.StatusOK || pidOf(after) != pidOf(before) {
		t.Fatalf("agent restarted: %q then %q %+v", before, after, done)
	}
}

// A silent agent is pointed out, and not stopped.
func TestACPQuietNotice(t *testing.T) {
	old := acpQuietFirst
	acpQuietFirst = 100 * time.Millisecond
	t.Cleanup(func() { acpQuietFirst = old })
	r := newACPRig(t)
	r.submit("SLOW")
	text, notices, done := r.finish()
	if done.Status != wire.StatusOK || text != "slow done" || !strings.Contains(strings.Join(notices, "\n"), "has sent nothing for") {
		t.Fatalf("turn = %q %q %+v", text, notices, done)
	}
}

// The permission wait must not bound the whole turn.
func TestACPLongTurnOutlastsPermissionWait(t *testing.T) {
	old := acpPermissionTimeout
	acpPermissionTimeout = 100 * time.Millisecond
	t.Cleanup(func() { acpPermissionTimeout = old })
	r := newACPRig(t)
	if text, done := r.turn("SLOW"); done.Status != wire.StatusOK || text != "slow done" {
		t.Fatalf("turn = %q %+v", text, done)
	}
}

// An ACP agent running a thread follows the thread's rules: refused in the
// background, where nobody can be asked, and put to the user in the
// foreground. It must not fall back to ToolNexus's default, which allows
// everything.
func TestACPThreadPermission(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		background       bool
		asks             int
	}{
		{"background", ModeDefault, "chose=no-once", true, 0},
		{"background bypass", ModeBypass, "chose=yes-once", true, 0},
		{"foreground asks", ModeDefault, "chose=yes-once", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMailRig(t, nil)
			r.e.provider = Provider{ACP: []string{os.Args[0]}, ACPEnv: []string{"KARYA_FAKE_ACP=1", "KARYA_FAKE_ACP_PERM=1"}, Model: "default"}
			var asks atomic.Int32
			ti := &turnInfo{session: mailSess, p: r.e.provider, h: TurnHooks{Mode: tc.mode, WaitFor: func(q tn.Request) (tn.Answer, error) {
				asks.Add(1)
				return tn.Answer{ID: q.ID, Ok: true, Data: map[string]any{"value": AllowOnce}}, nil
			}}}
			ctx := context.WithValue(context.Background(), turnKey{}, ti)
			res, err := r.e.threadSpawnTool([]string{"general"}).Execute(map[string]any{"prompt": "go", "background": tc.background}, &tn.ToolContext{Ctx: ctx, CallID: "c1"})
			if err != nil || res.IsError {
				t.Fatal(err, res.Output)
			}
			ms := r.e.Threads(mailSess)
			id := ms[len(ms)-1].ID
			eventually(t, "the agent's reply", func() bool { return strings.Contains(r.saved(id), "chose=") })
			if got := r.saved(id); !strings.Contains(got, tc.want) || int(asks.Load()) != tc.asks {
				t.Fatalf("want %s and %d asks, got %d asks in %s", tc.want, tc.asks, asks.Load(), got)
			}
		})
	}
}
