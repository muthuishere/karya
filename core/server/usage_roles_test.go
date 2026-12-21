package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/providers"
)

type spent struct {
	calls                int
	in, out, read, write int64
}

func (s *spent) add(in, out, read, write int64) {
	s.calls++
	s.in, s.out, s.read, s.write = s.in+in, s.out+out, s.read+read, s.write+write
}

// Every model call Karya makes is one row in the ledger, under what it was
// for and the model it really used, with the numbers the provider reported.
func TestEveryModelCallIsInTheLedgerOnce(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			home := isolate(t)
			t.Setenv("FAKE_KEY", "fake-local-key")
			t.Setenv("KARYA_ADVISOR_MODEL", "one/strong")
			t.Setenv("KARYA_WEB_FETCH_MODEL", "one/reader")
			agents := filepath.Join(home, ".karya", "agents")
			if err := os.MkdirAll(agents, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, s := range map[string]string{
				"watched": "---\ndescription: d\nobserver: watcher\n---\nYou are the WATCHED worker.",
				"watcher": "---\ndescription: d\n---\nYou are the WATCHER.",
			} {
				if err := os.WriteFile(filepath.Join(agents, name+".md"), []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// What the provider says it was asked for, by role and model.
			sent := map[string]*spent{}
			mains, results := 0, []string{}
			f := newScriptedLLM(t, style, func(c llmCall, n int) llmReply {
				rp := llmReply{in: 100 + n, out: 10 + n, read: 1000 * n, write: 7 * n}
				role := "?"
				afterTool := strings.Contains(c.messages(), "tool_use_id") || strings.Contains(c.messages(), "tool_call_id")
				work := func(done string) {
					if rp.text = done; !afterTool {
						rp.text, rp.tool, rp.args = "", "glob", map[string]any{"pattern": "*.none"}
					}
				}
				switch {
				case isSummaryCall(c):
					role, rp.text = roleSummary, "a short summary"
				case strings.Contains(c.system, "HOOK-CHECK"):
					role, rp.text = roleHook, "fine"
				case strings.Contains(c.system, "READ-PAGE"):
					role, rp.text = roleWeb, "the page says hello"
				case strings.Contains(c.system, "PERSONA"):
					role, rp.text = roleHuddle, `{"stance":"yes"}`
				case strings.Contains(c.system, "You are the WATCHED worker."):
					role = roleThread
					work("thread report")
				case strings.Contains(c.system, "You are the WATCHER."):
					role, rp.text = roleObserver, "nothing to report"
				case strings.HasPrefix(c.system, subagentSoul):
					role = roleChild
					work("child report")
				case strings.HasPrefix(c.system, advisorSoul):
					role = roleChild
					rp.text = "advice"
				default:
					role = roleMain
					if mains > 0 && mains < 4 {
						results = append(results, newestToolResult(c))
					}
					switch mains++; mains {
					case 1:
						rp.tool, rp.args = "task", map[string]any{"prompt": "CHILD"}
					case 2:
						rp.tool, rp.args = "task", map[string]any{"prompt": "ADVICE?", "agent": "advisor"}
					case 3:
						rp.tool, rp.args = "thread_spawn", map[string]any{"prompt": "THREAD", "agent": "watched", "background": false}
					default:
						rp.text = "all done"
					}
				}
				key := role + " one/" + c.model
				if sent[key] == nil {
					sent[key] = &spent{}
				}
				sent[key].add(int64(rp.in), int64(rp.out), int64(rp.read), int64(rp.write))
				return rp
			})

			cfg := fmt.Sprintf(`{"model":"one/m1","provider":{"one":{"style":%q,"baseURL":%q,"key":"env:FAKE_KEY"}}}`, style, f.URL)
			if err := os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			e, root, _ := newEngine(t, f.provider())
			reg, err := providers.Load(home, root)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.UseRegistry(reg, ""); err != nil {
				t.Fatal(err)
			}
			s := New("tok", nil)
			s.SetEngine(e, nil)
			ctx := context.Background()

			runTurn(t, e, "s1", "do everything")
			if _, err := queryHandover(s, ctx, "s1", ""); err != nil {
				t.Fatal(err)
			}
			runTurn(t, e, "s1", "one more")
			if _, err := e.Compact(ctx, "s1", ""); err != nil {
				t.Fatal(err)
			}
			for _, model := range []string{"one/cheap", "cheaper"} { // a hook names a model with or without its provider
				if _, err := (hookRuntime{e}).Prompt(ctx, "s1", model, "HOOK-CHECK", "ok?"); err != nil {
					t.Fatal(err)
				}
			}
			p, err := e.ProviderFor("s1")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.webSummarizer(toolCtx("s1", p))(ctx, "READ-PAGE", "what does it say?"); err != nil {
				t.Fatal(err)
			}
			var v map[string]any
			if err := e.speaker("s1", p).ask(ctx, "PERSONA", "well?", &v); err != nil {
				t.Fatal(err)
			}

			want := []string{"child one/m1", "child one/strong", "hook one/cheap", "hook one/cheaper", "huddle one/m1", "main one/m1", "observer one/m1", "summary one/m1", "thread one/m1", "web one/reader"}
			var got []string
			for k := range sent {
				got = append(got, k)
			}
			sort.Strings(got)
			if js(got) != js(want) {
				t.Fatalf("the provider saw calls for %v, want %v; the test proves nothing", got, want)
			}

			total := 0
			for _, x := range sent {
				total += x.calls
			}
			// A row is written when the response body ends, which can be just
			// after the turn does.
			var rows []UsageLedgerEntry
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if rows, err = readUsageLedger(time.Time{}, root); err != nil {
					t.Fatal(err)
				}
				if len(rows) >= total || time.Now().After(end) {
					break
				}
			}
			book := map[string]*spent{}
			for _, r := range rows {
				key := r.Role + " " + r.Provider + "/" + r.Model
				if book[key] == nil {
					book[key] = &spent{}
				}
				book[key].add(r.Input, r.Output, r.CacheRead, r.CacheWrite)
				if !strings.HasPrefix(r.Session, "s1") && r.Role != roleObserver {
					t.Errorf("a %s row is filed under session %q", r.Role, r.Session)
				}
			}
			for k, w := range sent {
				if g := book[k]; g == nil || *g != *w {
					t.Errorf("%s: ledger has %+v, the provider reported %+v", k, g, *w)
				}
			}
			for k, g := range book {
				if sent[k] == nil {
					t.Errorf("%s: ledger has %+v, but no such call was made", k, *g)
				}
			}

			// /usage adds it up and splits it by role.
			out, err := queryUsage(s, ctx, "", "all folder")
			if err != nil {
				t.Fatal(err)
			}
			var rep UsageReport
			if err := json.Unmarshal([]byte(out), &rep); err != nil {
				t.Fatal(err)
			}
			var sum spent
			for _, x := range sent {
				sum.calls += x.calls
				sum.in, sum.out, sum.read, sum.write = sum.in+x.in, sum.out+x.out, sum.read+x.read, sum.write+x.write
			}
			if (spent{rep.Calls, rep.Input, rep.Output, rep.CacheRead, rep.CacheWrite}) != sum {
				t.Errorf("/usage = %+v, the provider reported %+v", rep, sum)
			}
			if len(rep.ByRole) != 8 {
				t.Errorf("by role: %+v", rep.ByRole)
			}

			// What the main agent is told a sub-agent used.
			c := sent["child one/m1"]
			childIn := c.in
			if style == tn.StyleOpenAI { // prompt_tokens include the cache
				childIn += c.read + c.write
			}
			if len(results) != 3 {
				t.Fatalf("results = %q", results)
			}
			if m := regexp.MustCompile(`tokens: (\d+)`).FindStringSubmatch(results[0]); m == nil || m[1] != fmt.Sprint(childIn+c.out) {
				t.Errorf("sub-agent result says %v, want %d tokens: %q", m, childIn+c.out, results[0])
			}
		})
	}
}

// A thread's budget and its report use the provider's numbers: the calls of a
// thread are streamed, and an Anthropic stream repeats its input counts.
func TestThreadUsageIsWhatTheProviderReported(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			isolate(t)
			var n atomic.Int32
			f := newScriptedLLM(t, style, func(llmCall, int) llmReply {
				if n.Add(1)%2 == 1 {
					return llmReply{tool: "glob", args: map[string]any{"pattern": "*.none"}, in: 100, out: 10}
				}
				return llmReply{text: "report", in: 200, out: 20}
			})
			e, _, _ := newEngine(t, f.provider())
			notes := make(chan string, 4)
			e.threadMgr().notify = func(_, msg, _ string) { notes <- msg }
			run := func(args map[string]any, want string) {
				t.Helper()
				args["prompt"], args["background"] = "work", true
				if r := callTool(t, e, "thread_spawn", args, "s1"); r.IsError {
					t.Fatal(r.Output)
				}
				select {
				case msg := <-notes:
					if !strings.Contains(msg, want) {
						t.Errorf("the notification lacks %q: %q", want, msg)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the thread never ended")
				}
			}
			run(map[string]any{"name": "a"}, "tokens=300in/30out")
			run(map[string]any{"name": "b", "max_tokens": 100.0}, "limit=max_tokens")
			run(map[string]any{"name": "c", "max_tokens": 100000.0}, "status=completed")
		})
	}
}

// A model that takes over from an overloaded one is the one that is paid.
func TestLedgerNamesTheFallbackModel(t *testing.T) {
	e := newTestEngineBare()
	isolate(t)
	e.root = t.TempDir()
	f := newScriptedLLM(t, tn.StyleOpenAI, func(llmCall, int) llmReply { return llmReply{text: "ok", in: 5, out: 1} })
	p := f.provider()
	hc := e.oneShot("s1", roleMain, p)
	resp, err := hc.Post(f.URL, "application/json", strings.NewReader(`{"model":"model-b","messages":[{"role":"user","content":"hi, \"model\":\"x\""}]}`))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	rows, err := readUsageLedger(time.Time{}, "")
	if err != nil || len(rows) != 1 || rows[0].Provider != "fake" || rows[0].Model != "model-b" {
		t.Fatalf("rows = %+v, %v; want fake/model-b", rows, err)
	}
}

// A command that names a model has it for one turn; the calls after it are the
// session's own model's again.
func TestLedgerAfterACommandsModel(t *testing.T) {
	home := isolate(t)
	t.Setenv("FAKE_KEY", "fake-local-key")
	f := newScriptedLLM(t, tn.StyleOpenAI, func(llmCall, int) llmReply { return llmReply{text: "ok", in: 5, out: 1} })
	cfg := fmt.Sprintf(`{"model":"one/m1","provider":{"one":{"baseURL":%q,"key":"env:FAKE_KEY"},"two":{"baseURL":%q,"key":"env:FAKE_KEY"}}}`, f.URL, f.URL)
	if err := os.MkdirAll(filepath.Join(home, ".karya"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	e, root, _ := newEngine(t, f.provider())
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	runTurn(t, e, "s1", "one")
	ch, err := e.Stream(t.Context(), "s1", "two", TurnHooks{Mode: ModeBypass, Command: &CommandTurn{Name: "x", Model: "two/m2"}})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == "error" {
			t.Fatal(ev.Err)
		}
	}
	runTurn(t, e, "s1", "three")
	rows, err := readUsageLedger(time.Time{}, root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Provider+"/"+r.Model)
	}
	if js(got) != js([]string{"one/m1", "two/m2", "one/m1"}) {
		t.Fatalf("rows = %v", got)
	}
}
