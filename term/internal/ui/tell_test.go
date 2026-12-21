package ui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

func sendResult(t *testing.T, m *Model, r uiThreadOpResp) {
	t.Helper()
	b, _ := json.Marshal(r)
	m.Update(InMsg{wire.Result{Query: "thread_op", Output: string(b)}})
}

func lastOp(t *testing.T, r *recorder) (op struct {
	Op, From string
	Args     map[string]any
}) {
	t.Helper()
	qs := r.queries("thread_op")
	if len(qs) == 0 {
		t.Fatal("no thread_op sent")
	}
	if err := json.Unmarshal([]byte(qs[len(qs)-1].Arg), &op); err != nil {
		t.Fatal(err)
	}
	return op
}

// Typing in a working thread's view sends it a message as the user, and the
// view says what became of it, also when it failed.
func TestMessageToAWorkingThreadSaysWhatHappened(t *testing.T) {
	m, r := newM(t, Config{}, 120, 30)
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "running", Text: "builder"}})
	m.openThread(uiThread{ID: "thr-1", Name: "builder", Status: "input_needed", Question: "MAIN or DEV?"})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "asks: MAIN or DEV?") || !strings.Contains(v, "input_needed") {
		t.Fatalf("the question is not shown:\n%s", v)
	}
	typeInEnter(m, "DEV")
	if op := lastOp(t, r); op.Op != "send" || op.From != "user" || op.Args["thread"] != "thr-1" || op.Args["prompt"] != "DEV" {
		t.Fatalf("sent %+v", op)
	}
	sendResult(t, m, uiThreadOpResp{OK: true, Delivery: "queued", Output: "Queued for thread thr-1 (builder): it reads it before its next model call."})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "Queued for thread thr-1") {
		t.Fatalf("the outcome is not shown:\n%s", v)
	}
	typeInEnter(m, "again")
	m.Update(InMsg{wire.Result{Query: "thread_op", Error: true, Output: "thread thr-1: mailbox full"}})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "mailbox full") {
		t.Fatalf("the failure is not shown:\n%s", v)
	}
}

// A thread that starts asking while it is open: the event has no question,
// so the UI gets it and shows it.
func TestOpenThreadStartsAsking(t *testing.T) {
	m, r := newM(t, Config{}, 120, 30)
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "running", Text: "builder"}})
	m.openThread(m.threads[0])
	m.Update(InMsg{wire.ThreadEvent{Kind: "thread_status", ThreadID: "thr-1", Status: "input_needed", Text: "builder"}})
	if op := lastOp(t, r); op.Op != "list" {
		t.Fatalf("did not ask for the question: %+v", op)
	}
	sendResult(t, m, uiThreadOpResp{OK: true, Threads: []uiThread{{ID: "thr-1", Name: "builder", Status: "input_needed", Question: "which port?"}}})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "asks: which port?") {
		t.Fatalf("the question is not shown:\n%s", v)
	}
}

// The end of an open thread's turn is an event: its status changes and its
// answer is fetched.
func TestOpenThreadShowsItsAnswerWhenTheTurnEnds(t *testing.T) {
	m, r := newM(t, Config{}, 120, 30)
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "running", Text: "builder"}})
	m.threads[0].Question = "which port?"
	m.openThread(m.threads[0])
	before := len(r.queries("thread_op"))
	m.Update(InMsg{wire.ThreadEvent{Kind: "thread_status", ThreadID: "thr-1", Status: "running", Text: "builder"}})
	if len(r.queries("thread_op")) != before {
		t.Fatal("read again while it works")
	}
	m.Update(InMsg{wire.ThreadEvent{Kind: "thread_status", ThreadID: "thr-1", Status: "idle", Text: "builder"}})
	if op := lastOp(t, r); op.Op != "read" || op.Args["thread"] != "thr-1" || m.focusThread.Status != "idle" || m.focusThread.Question != "" {
		t.Fatalf("after the turn: sent %+v, thread %+v", op, m.focusThread)
	}
	sendResult(t, m, uiThreadOpResp{OK: true, Thread: &uiThread{ID: "thr-1", Name: "builder", Status: "idle"},
		Entries: []map[string]any{{"role": "user", "content": "go"}, {"role": "assistant", "content": "PORT-8123 it is"}}})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "PORT-8123 it is") {
		t.Fatalf("the answer is not shown:\n%s", v)
	}
}

// What the user was told about their last message stays when the thread is
// read again, before the answer; it goes with their next message.
func TestNotesStayWhenTheOpenThreadIsReadAgain(t *testing.T) {
	m, _ := newM(t, Config{}, 120, 40)
	m.Update(InMsg{wire.ThreadEvent{Kind: wire.KindThreadCreated, ThreadID: "thr-1", Status: "idle", Text: "builder"}})
	m.openThread(m.threads[0])
	reread := func(entries ...map[string]any) string {
		t.Helper()
		sendResult(t, m, uiThreadOpResp{OK: true, Thread: &uiThread{ID: "thr-1", Name: "builder", Status: "idle"}, Entries: entries})
		return ansi.Strip(m.ViewString())
	}
	user, reply := map[string]any{"role": "user", "content": "see @a.png"}, map[string]any{"role": "assistant", "content": "I-SEE-NOTHING"}
	m.sendToFocusedThread("see @a.png")
	m.Update(InMsg{wire.Notice{Text: "a.png LEFT-OUT"}})
	sendResult(t, m, uiThreadOpResp{OK: true, Delivery: "queued", Output: "QUEUED-FOR builder"})
	v := reread(user, reply)
	note, said, answer := strings.Index(v, "LEFT-OUT"), strings.Index(v, "QUEUED-FOR"), strings.Index(v, "I-SEE-NOTHING")
	if note < 0 || said < note || answer < said {
		t.Fatalf("notes gone or in the wrong place (%d %d %d):\n%s", note, said, answer, v)
	}
	if v = reread(user, reply); strings.Count(v, "LEFT-OUT") != 1 {
		t.Fatalf("read again:\n%s", v)
	}
	m.sendToFocusedThread("next")
	if v = reread(user, reply, map[string]any{"role": "user", "content": "next"}); strings.Contains(v, "LEFT-OUT") {
		t.Fatalf("an old note stays for ever:\n%s", v)
	}
}

// /tell reaches any agent, and m in a running sub-agent's view starts one.
func TestTellARunningSubAgent(t *testing.T) {
	m, r := newM(t, Config{}, 120, 30)
	m.Update(InMsg{wire.ToolCall{ID: "call-7", Name: "task", Args: map[string]any{"prompt": "look around"}}})
	subs := m.tr.subs()
	if len(subs) != 1 {
		t.Fatalf("%d sub-agents", len(subs))
	}
	m.openSub(subs[0])
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "m message") {
		t.Fatalf("no hint:\n%s", v)
	}
	m.Update(kp("m"))
	if m.focus != nil || m.comp.Value() != "/tell call-7 " {
		t.Fatalf("focus=%v composer=%q", m.focus, m.comp.Value())
	}
	typeInEnter(m, "check the logs too")
	if op := lastOp(t, r); op.Op != "send" || op.From != "user" || op.Args["thread"] != "call-7" || op.Args["prompt"] != "check the logs too" {
		t.Fatalf("sent %+v", op)
	}
	sendResult(t, m, uiThreadOpResp{OK: true, Delivery: "queued", Output: "Queued for sub-agent call-7: it reads it before its next model call."})
	if v := ansi.Strip(m.ViewString()); !strings.Contains(v, "Queued for sub-agent call-7") {
		t.Fatalf("the outcome is not shown:\n%s", v)
	}
	before := len(r.queries("thread_op"))
	typeInEnter(m, "/tell call-7")
	if len(r.queries("thread_op")) != before || !strings.Contains(ansi.Strip(m.ViewString()), "usage: /tell") {
		t.Fatal("/tell without a message must explain itself")
	}
}
