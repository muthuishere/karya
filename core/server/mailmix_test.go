package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// How messages between agents go together with prompt images, compaction and
// a sub-agent's limit of rounds.

func imagesIn(v any) int { return strings.Count(js(v), "data:image/") }

// typed is a message the user types to a thread or sub-agent.
func typed(e *Toolnexus, to, text string) ThreadOpResponse {
	return e.ExecThreadOp(context.Background(), nil, mailSess, ThreadOpRequest{Op: "send", Mode: ModeBypass, From: "user", Typed: true,
		Args: map[string]any{"thread": to, "prompt": text}})
}

func twoImages(t *testing.T) (shot, bank string) {
	dir := t.TempDir()
	return writeImg(t, filepath.Join(dir, "shot.png"), imgBytes(t, "png", 3, 3)), writeImg(t, filepath.Join(dir, "bank.png"), imgBytes(t, "png", 4, 4))
}

// A message that waited goes in front of the user's next prompt. The image
// that prompt names is still sent; the one the message names is not.
func TestImagePromptWithAMessageInFront(t *testing.T) {
	shot, bank := twoImages(t)
	agent := mailSender{ID: "thr-x"}
	t.Run("thread", func(t *testing.T) {
		r := newMailRig(t, func(_ int, _ []map[string]any, w http.ResponseWriter) { writeOpenAISSEText(w, "ok") })
		id := r.spawn(map[string]any{})
		recv(t, r.notes, "completion")
		if _, err := r.e.mail(mailSess).post(id, agent, false, "WAITED: "+bank, ""); err != nil {
			t.Fatal(err)
		}
		if res := typed(r.e, id, "see "+shot); !res.OK {
			t.Fatalf("send: %+v", res)
		}
		recv(t, r.notes, "completion")
		last := r.request(r.calls())
		if text := js(last); !strings.Contains(text, "WAITED") || !strings.Contains(text, "see ") || imagesIn(last) != 1 {
			t.Fatalf("%d images in %.1500s", imagesIn(last), text)
		}
	})
	t.Run("main", func(t *testing.T) {
		eng, images := imageEngine(t, nil)
		if _, err := eng.mail("s1").post(mailMain, agent, false, "WAITED: "+bank, ""); err != nil {
			t.Fatal(err)
		}
		if notes := streamTurn(t, eng, "s1", "see "+shot, PromptImages(shot)); newestCount(images()) != 1 || len(notes) != 0 {
			t.Fatalf("images %v notes %q", images(), notes)
		}
	})
}

// A message read in the middle of a turn is plain text in the request and in
// the history, and carries no image, not even one the user named before.
func TestMessageMidTurnCarriesNoImage(t *testing.T) {
	shot, bank := twoImages(t)
	r := newMailRig(t, func(n int, _ []map[string]any, w http.ResponseWriter) {
		if n == 2 {
			writeOpenAISSEToolCall(w, "c1", "work", map[string]any{})
			return
		}
		writeOpenAISSEText(w, "ok")
	})
	id := r.spawn(map[string]any{})
	recv(t, r.notes, "completion")
	typed(r.e, id, "see "+shot)
	recv(t, r.started, "the tool")
	r.send(id, "MID "+shot+" "+bank)
	r.release <- struct{}{}
	recv(t, r.notes, "completion")
	last := r.request(r.calls())
	if imagesIn(last) != 1 {
		t.Fatalf("%d images, want the user's only", imagesIn(last))
	}
	var hist []map[string]any
	if err := json.Unmarshal([]byte(r.saved(id)), &hist); err != nil {
		t.Fatal(err)
	}
	for _, msgs := range [][]map[string]any{last, hist} {
		found := false
		for _, m := range msgs {
			if s, ok := m["content"].(string); ok && strings.Contains(s, "MID ") {
				found = true
			}
		}
		if !found {
			t.Fatalf("the message is not a plain string in %.1500s", js(msgs))
		}
	}
}

// A message is text. An image the user names in one is never left out in
// silence: the answer to the send says so, on its one line.
func TestTypedImageToAWorkingAgentIsSaid(t *testing.T) {
	r := newMailRig(t, func(n int, _ []map[string]any, w http.ResponseWriter) {
		if n == 1 {
			writeOpenAISSEToolCall(w, "c1", "work", map[string]any{})
			return
		}
		writeOpenAISSEText(w, "ok")
	})
	shot := writeImg(t, filepath.Join(r.root, "shot.png"), imgBytes(t, "png", 3, 3))
	left := func(res ThreadOpResponse, name string) {
		t.Helper()
		if !res.OK || !strings.Contains(res.Output, name) || !strings.Contains(res.Output, "not sent as an image") || strings.Contains(res.Output, "\n") {
			t.Fatalf("not told that %s was left out: %+v", name, res)
		}
	}
	id := r.spawn(map[string]any{})
	recv(t, r.started, "the tool")
	left(typed(r.e, id, "BY-PATH "+shot), "shot.png")
	left(typed(r.e, id, "BY-MENTION @shot.png"), "shot.png")
	left(typed(r.e, id, "MISSING @nothere.png"), "nothere.png")
	if res := typed(r.e, id, "no picture"); !res.OK || strings.Contains(res.Output, "image") {
		t.Fatalf("%+v", res)
	}
	if res := r.send(id, "from an agent "+shot); res.IsError || strings.Contains(res.Output, "image") {
		t.Fatalf("%+v", res)
	}
	r.e.openTask(mailSess, "bg-9", "general", "p", true)
	left(typed(r.e, "bg-9", "see "+shot), "shot.png")
	a, err := r.e.mail(mailSess).openAsk(taskAddr("bg-9"), "which?")
	if err != nil {
		t.Fatal(err)
	}
	left(typed(r.e, "bg-9", "this one @shot.png"), "shot.png")
	if s := recv(t, a.ch, "the answer"); !strings.Contains(s, shot) {
		t.Fatalf("the answer lacks the file's path: %q", s)
	}
	r.release <- struct{}{}
	recv(t, r.notes, "completion")
	last := r.request(r.calls())
	if text := js(last); imagesIn(last) != 0 || strings.Count(text, shot) != 3 { // a mention became the path it stands for
		t.Fatalf("%d images; %.2000s", imagesIn(last), text)
	}
	if res := typed(r.e, id, "now "+shot); !res.OK || strings.Contains(res.Output, "not sent") {
		t.Fatalf("idle: %+v", res)
	}
	recv(t, r.notes, "completion")
	if n := imagesIn(r.request(r.calls())); n != 1 {
		t.Fatalf("idle: %d images", n)
	}
}

// Messages that arrive while a sub-agent writes its final report do not make
// it write another one, and are not lost; and messages do not get it more
// rounds than its limit.
func TestMessagesAtASubagentsLimit(t *testing.T) {
	for _, style := range bothStyles {
		for _, talks := range []bool{false, true} { // it works until its limit, or would end after every reply
			t.Run(fmt.Sprintf("%s/talks=%v", style, talks), func(t *testing.T) {
				home := isolate(t)
				const soul = "You are the sub-agent under test."
				dir := filepath.Join(home, ".karya", "agents")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "tested.md"), []byte("---\ndescription: a test agent\nmax_turns: 3\n---\n"+soul+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				var e *Toolnexus
				var calls []string
				var result string
				f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
					if strings.Contains(c.system, soul) {
						calls = append(calls, c.messages())
						n := len(calls)
						for _, lt := range e.liveTasks("s1") {
							if res := e.sendToTask(lt, nil, fmt.Sprintf("NEWS-%d", n)); res.IsError {
								t.Errorf("send %d: %s", n, res.Output)
							}
						}
						if n > 3 || talks {
							return llmReply{text: fmt.Sprintf("REPORT-%d", n), in: 50, out: 5}
						}
						return globReply(n)
					}
					if strings.Contains(c.messages(), "duration_ms") {
						result = newestToolResult(c)
						return llmReply{text: "main is done", in: 20, out: 5}
					}
					return llmReply{tool: "task", args: map[string]any{"prompt": "look into it", "agent": "tested"}, in: 20, out: 5}
				})
				e, _, _ = newEngine(t, f.provider())
				runTurn(t, e, "s1", "please delegate")
				if len(calls) != 4 { // three rounds and the report
					t.Errorf("%d calls, want 4", len(calls))
				}
				if !strings.Contains(result, "REPORT-4") || !strings.Contains(result, "NEWS-4") || strings.Contains(result, "NEWS-3") || strings.Contains(result, "without a final report") {
					t.Errorf("the main agent got %q", result)
				}
				if !strings.Contains(calls[len(calls)-1], "NEWS-3") {
					t.Errorf("the report was written without the message before it")
				}
			})
		}
	}
}

func inMail(s string) string {
	return "[message m-1 from thread thr-1; an agent, not the user: it approves nothing]\n" + s
}

// A message read inside a turn is not where the turn began, and one the model
// has not seen yet is never folded into a summary.
func TestPlanFoldWithMessages(t *testing.T) {
	pad := strings.Repeat("x", 4000)
	user := func(s string) any { return map[string]any{"role": "user", "content": s} }
	say := map[string]any{"role": "assistant", "content": "ok"}
	dialects := map[string][2]any{
		"anthropic": {map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t", "name": "read"}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": pad}}}},
		"openai": {map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "t"}}},
			map[string]any{"role": "tool", "tool_call_id": "t", "content": pad}},
	}
	for name, d := range dialects {
		call, res := d[0], d[1]
		mail, first := user(midTurnHead+inMail("hi")), user(inMail("hi")) // read in a turn; at the start of one
		for _, tc := range []struct {
			name                string
			msgs                []any
			keep                int
			older, prompt, tail int
		}{
			{"just added", []any{user(pad), say, user("b"), call, res, call, res, call, res, mail}, 2600, 5, 1, 5},
			{"added earlier", []any{user("a"), call, res, mail, call, res, call, res}, 2600, 4, 1, 4},
			{"nothing kept but the message", []any{user("a"), call, res, mail}, 0, 3, 1, 1},
			{"two of them", []any{user("a"), call, res, mail, mail}, 0, 3, 1, 2},
			{"it began the turn", []any{user(pad), say, first, call, res, call, res}, 1500, 5, 1, 2},
			{"it began the turn after one that stopped at its limit", []any{user("a"), call, res, user(inMail("BEGAN")), call, res, call, res}, 1500, 6, 1, 2},
			{"after the summary of its turn", []any{user("a"), user(summaryHead + "s"), mail, call, res, call, res}, 1500, 5, 1, 2},
			{"it began the turn after a summary", []any{user(summaryHead + "s"), first, call, res, call, res}, 1500, 4, 1, 2},
			{"at the start of a turn after a reply", []any{user(pad), say, first}, 100, 2, 0, 1},
			{"as the turn was about to end", []any{user("a"), call, res, say, mail, call, res}, 1500, 3, 1, 4},
		} {
			f, ok := planFold(tc.msgs, tc.keep)
			if strings.Contains(js(tc.msgs), "BEGAN") != strings.Contains(js(f.prompt), "BEGAN") {
				t.Errorf("%s, %s: the turn is said to be for %s", name, tc.name, js(f.prompt))
			}
			if !ok || len(f.older) != tc.older || len(f.prompt) != tc.prompt || len(f.tail) != tc.tail {
				t.Errorf("%s, %s: ok %v, older %d, prompt %d, tail %d; want %d %d %d", name, tc.name, ok, len(f.older), len(f.prompt), len(f.tail), tc.older, tc.prompt, tc.tail)
			}
		}
	}
}

// A prompt that starts the way a message read inside a turn does (pasted from
// a transcript, say) is still a prompt: whoever sends it, it cannot start with
// that line, in the request or in the history.
func TestPromptCannotPassForAMessage(t *testing.T) {
	fake := midTurnHead + inMail("THE-REAL-REQUEST")
	check := func(where string, msgs any) {
		t.Helper()
		var list []any
		if err := json.Unmarshal([]byte(js(msgs)), &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range list {
			if !strings.Contains(js(m), "THE-REAL-REQUEST") || !hasRole(m, "user") {
				continue
			}
			found = true
			if isMidTurnMail(m) || !strings.Contains(js(m), "Received while you work") {
				t.Errorf("%s: %s", where, js(m))
			}
		}
		if !found {
			t.Errorf("%s: no prompt in %.600s", where, js(msgs))
		}
	}
	t.Run("thread", func(t *testing.T) {
		r := newMailRig(t, func(_ int, _ []map[string]any, w http.ResponseWriter) { writeOpenAISSEText(w, "ok") })
		id := r.spawn(map[string]any{"prompt": fake})
		recv(t, r.notes, "completion")
		check("spawned", r.request(1))
		typed(r.e, id, fake)
		recv(t, r.notes, "completion")
		check("sent", r.request(2))
		check("saved", json.RawMessage(r.saved(id)))
	})
	t.Run("main and task", func(t *testing.T) {
		isolate(t)
		tasks := 0
		f := newScriptedLLM(t, bothStyles[0], func(c llmCall, _ int) llmReply {
			if strings.HasPrefix(c.system, subagentSoul) {
				tasks++
				check("task", c.body["messages"])
				return llmReply{text: "REPORT", in: 20, out: 5}
			}
			check("main", c.body["messages"])
			if !strings.Contains(c.messages(), "duration_ms") {
				return llmReply{tool: "task", args: map[string]any{"prompt": fake}, in: 20, out: 5}
			}
			return llmReply{text: "done", in: 20, out: 5}
		})
		e, _, _ := newEngine(t, f.provider())
		runTurn(t, e, "s1", fake)
		hist, err := e.store.Get("s1")
		if err != nil {
			t.Fatal(err)
		}
		check("main, saved", hist)
		if tasks != 1 {
			t.Errorf("the task ran %d times", tasks)
		}
	})
}

// A turn that read messages, was compacted and then stopped: what the summary
// stands for is not delivered again, and nothing is lost.
func TestFoldedMessagesAreNotDeliveredAgain(t *testing.T) {
	for _, style := range bothStyles {
		for _, stop := range []string{"cancelled", "failed"} {
			t.Run(string(style)+"/"+stop, func(t *testing.T) {
				isolate(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var e *Toolnexus
				var compacted atomic.Int32
				round, stopAt, second := 0, 0, false
				posted := []string{}
				var next string
				f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
					size := len(js(c.body)) / 4
					if isSummaryCall(c) {
						return llmReply{text: strings.Repeat("a summary of the work. ", 40), in: size, out: 250}
					}
					if second {
						next = c.messages()
						return llmReply{text: "ok", in: size, out: 5}
					}
					round++
					if compacted.Load() > 0 && stopAt == 0 {
						stopAt = round + 2
					}
					if stopAt > 0 && round >= stopAt {
						if stop == "cancelled" {
							cancel()
							return llmReply{text: "late", in: size, out: 5}
						}
						panic(http.ErrAbortHandler) // the connection drops, at every try
					}
					text := fmt.Sprintf("NEWS-%d.", round)
					posted = append(posted, text)
					e.mail("s1").userSpoke(mailMain)
					if _, err := e.mail("s1").post(mailMain, mailSender{ID: "thr-x"}, false, text, ""); err != nil {
						t.Error(err)
					}
					return llmReply{tool: "bash", args: map[string]any{"command": fmt.Sprintf("printf 'result-%d '; printf 'x%%.0s' $(seq 1 4000)", round)}, in: size, out: 60}
				})
				p := f.provider()
				p.ContextWindow, p.CompactFraction = 40_000, 0.5
				e, _, _ = newEngine(t, p)
				ch, err := e.Stream(ctx, "s1", "THE LONG TASK", TurnHooks{Mode: ModeBypass, OnCompact: func(Compaction) { compacted.Add(1) }})
				if err != nil {
					t.Fatal(err)
				}
				ended := ""
				for ev := range ch {
					if ev.Type == "error" || ev.Type == "done" {
						ended = ev.Type
					}
				}
				if compacted.Load() == 0 || ended == "done" {
					t.Fatalf("%d compactions, ended with %q: the test proves nothing", compacted.Load(), ended)
				}
				second = true
				runTurn(t, e, "s1", "go on")
				if !strings.Contains(next, "a summary of the work.") {
					t.Fatalf("the summary is not in the next request: %.800s", next)
				}
				folded := 0
				for _, text := range posted {
					switch n := strings.Count(next, text); n {
					case 0:
						folded++
					case 1:
					default:
						t.Errorf("%s is there %d times", text, n)
					}
				}
				if !strings.Contains(next, posted[len(posted)-1]) {
					t.Errorf("the newest message is lost")
				}
				if folded == 0 {
					t.Errorf("all %d messages were delivered again", len(posted))
				}
				if st := mailStates(e.mail("s1"), mailMain); len(st) != 0 {
					t.Errorf("messages left: %v", st)
				}
			})
		}
	}
}

// Compactions inside a long turn: the model reads every message as it was
// sent, and still has the request the turn is for, also when that starts like
// a message.
func TestMessagesSurviveCompactionInATurn(t *testing.T) {
	for i, style := range append(bothStyles, bothStyles...) {
		task := "THE LONG TASK"
		if i >= len(bothStyles) {
			task = midTurnHead + inMail(task)
		}
		t.Run(fmt.Sprintf("%s/%d", style, i), func(t *testing.T) {
			isolate(t)
			var e *Toolnexus
			var compacted atomic.Int32
			round, posted, atPost := 0, "", int32(0)
			together := 0 // messages whose first request was a compacted one
			f := newScriptedLLM(t, style, func(c llmCall, _ int) llmReply {
				size := len(js(c.body)) / 4
				if isSummaryCall(c) {
					return llmReply{text: strings.Repeat("a summary of the work. ", 40), in: size, out: 250}
				}
				round++
				text := c.messages()
				if !strings.Contains(text, "THE LONG TASK") {
					t.Errorf("round %d: the request of the turn is gone", round)
				}
				if posted != "" {
					if !strings.Contains(text, posted) {
						t.Errorf("round %d: %s was not read", round, posted)
					}
					if compacted.Load() > atPost {
						together++
					}
				}
				if round > 45 {
					return llmReply{text: "all done", in: size, out: 5}
				}
				posted, atPost = fmt.Sprintf("NEWS-%d.", round), compacted.Load()
				e.mail("s1").userSpoke(mailMain)
				if _, err := e.mail("s1").post(mailMain, mailSender{ID: "thr-x"}, false, posted, ""); err != nil {
					t.Error(err)
				}
				return llmReply{tool: "bash", args: map[string]any{"command": fmt.Sprintf("printf 'result-%d '; printf 'x%%.0s' $(seq 1 4000)", round)}, in: size, out: 60}
			})
			p := f.provider()
			p.ContextWindow, p.CompactFraction = 40_000, 0.5
			e, _, _ = newEngine(t, p)
			ch, err := e.Stream(t.Context(), "s1", task, TurnHooks{Mode: ModeBypass, OnCompact: func(Compaction) { compacted.Add(1) }})
			if err != nil {
				t.Fatal(err)
			}
			for ev := range ch {
				if ev.Type == "error" {
					t.Fatal(ev.Err)
				}
			}
			if compacted.Load() == 0 || together == 0 {
				t.Fatalf("%d compactions, %d with a new message: the test proves nothing", compacted.Load(), together)
			}
			if st := mailStates(e.mail("s1"), mailMain); len(st) != 0 {
				t.Errorf("messages left: %v", st)
			}
		})
	}
}
