//go:build !windows

package e2e

// The surface x harness matrix: every way a script or another agent drives
// Karya (karya -p in each output format, ask --json, -c / --resume, rewind,
// export, threads, karya mcp, karya acp, karya ctl), under each harness,
// against a scripted fake model. Test names read as
// Matrix/<surface>/<harness>[/<permission>] so a go test -json run turns
// straight into a pass/fail grid.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

var harnesses = []string{"standard", "freehand", "codemode"}

// knownBug skips with the reason unless KARYA_E2E_KNOWN=1, which turns it
// into a failure. A test that hits a bug still open on main calls this, so
// task check stays green and the bug stays visible (go test -v shows SKIP
// with the reason; task e2e:known runs them as failures).
func knownBug(t *testing.T, id, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	if os.Getenv("KARYA_E2E_KNOWN") == "1" {
		t.Errorf("KNOWN BUG %s: %s", id, msg)
		return
	}
	t.Skipf("KNOWN BUG %s (KARYA_E2E_KNOWN=1 runs it): %s", id, msg)
}

// shellCall is the call a model makes to run cmd under harness: bash for
// standard and freehand, a REPL script for codemode. cmd must not hold a
// backtick.
func shellCall(harness, cmd string) reply {
	if harness == "codemode" {
		return reply{calls: []toolCall{{"REPL", map[string]any{"code": "const out = await $`" + cmd + "`;\nout"}}}}
	}
	return bash(cmd)
}

// harnessModel is a stateless model that works under any harness:
// "RUN:<cmd>" runs cmd with the harness's shell tool and then reports what
// it saw; "1 + 1" is answered "2"; anything else is echoed.
func harnessModel(harness string) func(apiCall) reply {
	return func(c apiCall) reply {
		prompt, at := userTurn(c)
		if at < 0 {
			return reply{text: "no prompt"}
		}
		done := resultsSince(c, at)
		if i := strings.Index(prompt, "RUN:"); i >= 0 {
			if len(done) == 0 {
				return shellCall(harness, strings.TrimSpace(prompt[i+4:]))
			}
			return reply{text: "saw: " + done[0].text}
		}
		if strings.Contains(prompt, "1 + 1") {
			return reply{text: "2"}
		}
		return reply{text: "echo: " + prompt}
	}
}

// harnessOf names the harness a request was built by, from its tools.
func harnessOf(c apiCall) string {
	names := toolNames(c)
	switch {
	case slices.Contains(names, "REPL"):
		return "codemode"
	case isFreehandTools(names):
		return "freehand"
	case slices.Contains(names, "tool_search"):
		return "standard"
	}
	return fmt.Sprintf("unknown%v", names)
}

// isFreehandTools: freehand offers bash alone (every other tool is reached
// through tn-tool), plus the read-only and plan tools in Plan Mode.
func isFreehandTools(names []string) bool {
	if slices.Equal(names, []string{"bash"}) {
		return true
	}
	plan := []string{"bash", "exit_plan_mode", "glob", "grep", "read", "write_plan"}
	got := slices.Sorted(slices.Values(names))
	return slices.Equal(got, plan)
}

// threadHarnessOf names the harness of a sub-agent thread's request. A
// sub-agent's standard tool set is flat (no tool_search); a freehand thread
// offers bash alone.
func threadHarnessOf(c apiCall) string {
	names := toolNames(c)
	switch {
	case slices.Contains(names, "REPL"):
		return "codemode"
	case slices.Equal(names, []string{"bash"}):
		return "freehand"
	}
	return "standard"
}

// exe runs `karya args...` in dir with the env's variables plus extra,
// bounded by limit. Exit code -1 means it was killed at the limit.
func (e *env) exe(dir string, limit time.Duration, extra []string, stdin string, args ...string) (string, string, int) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.bin, args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.vars...), extra...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	if ctx.Err() != nil {
		code = -1
	} else if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatalf("karya %v: %v", args, err)
	}
	return so.String(), se.String(), code
}

// rpcConn is a line-delimited JSON-RPC 2.0 peer over a child's stdio
// (karya mcp, karya acp). Replies are matched by id; requests the child
// makes are answered by onRequest; notifications are kept.
type rpcConn struct {
	t         *testing.T
	in        io.WriteCloser
	msgs      chan map[string]any
	notes     []map[string]any
	onRequest func(m map[string]any) any // the result to send back
	raw       []string
}

func (e *env) startRPC(extra []string, args ...string) *rpcConn {
	t := e.t
	cmd := exec.Command(e.bin, args...)
	cmd.Env = append(append([]string{}, e.vars...), extra...)
	in, _ := cmd.StdinPipe()
	outp, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &rpcConn{t: t, in: in, msgs: make(chan map[string]any, 256)}
	t.Cleanup(func() { in.Close(); cmd.Process.Kill(); cmd.Wait() })
	go func() {
		sc := bufio.NewScanner(outp)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				c.msgs <- m
			}
		}
		close(c.msgs)
	}()
	return c
}

func (c *rpcConn) write(line string) { c.in.Write([]byte(line + "\n")) }

func (c *rpcConn) send(v map[string]any) {
	v["jsonrpc"] = "2.0"
	b, _ := json.Marshal(v)
	c.write(string(b))
}

// wait reads until the reply with id arrives (id nil: a reply with no id,
// as a parse error has), answering the child's requests on the way.
func (c *rpcConn) wait(id any, limit time.Duration) map[string]any {
	c.t.Helper()
	deadline := time.After(limit)
	want := fmt.Sprint(id)
	for {
		select {
		case m, ok := <-c.msgs:
			if !ok {
				c.t.Fatalf("the peer exited while waiting for reply %v", id)
			}
			if method, _ := m["method"].(string); method != "" {
				if m["id"] != nil && c.onRequest != nil {
					c.send(map[string]any{"id": m["id"], "result": c.onRequest(m)})
				} else if m["id"] == nil {
					c.notes = append(c.notes, m)
				}
				continue
			}
			if (id == nil && m["id"] == nil) || (id != nil && m["id"] != nil && fmt.Sprint(m["id"]) == want) {
				return m
			}
		case <-deadline:
			c.t.Fatalf("no reply %v within %s", id, limit)
		}
	}
}

func (c *rpcConn) call(id int, method string, params any, limit time.Duration) map[string]any {
	c.t.Helper()
	c.send(map[string]any{"id": id, "method": method, "params": params})
	return c.wait(id, limit)
}

func errCode(m map[string]any) int {
	e, _ := m["error"].(map[string]any)
	f, _ := e["code"].(float64)
	return int(f)
}
