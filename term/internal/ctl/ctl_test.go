package ctl

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The wire format: one JSON request per line in, one JSON response per
// line out, several on one connection, large payloads intact.
func TestProtocolNDJSON(t *testing.T) {
	a, b := net.Pipe()
	big := strings.Repeat("x", 200<<10) // past a default 64 KB line scanner
	go Serve(b, func(r Request) Response {
		switch r.Cmd {
		case "read":
			return Reply(map[string]string{"screen": big})
		case "type":
			return Reply(map[string]string{"got": r.Arg})
		}
		return Fail(os.ErrInvalid)
	})
	defer a.Close()
	go a.Write([]byte(`{"cmd":"type","arg":"hi"}` + "\n" + `{"cmd":"read"}` + "\n" + `{"cmd":"nope"}` + "\n" + "not json\n"))
	rd := bufio.NewReader(a)
	var lines []string
	for i := 0; i < 4; i++ {
		l, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		lines = append(lines, l)
	}
	var r [4]Response
	for i, l := range lines {
		if err := json.Unmarshal([]byte(l), &r[i]); err != nil {
			t.Fatalf("line %d not json: %v", i, err)
		}
	}
	if !r[0].OK || string(r[0].Data) != `{"got":"hi"}` {
		t.Fatalf("type: %+v", r[0])
	}
	var s struct{ Screen string }
	json.Unmarshal(r[1].Data, &s)
	if !r[1].OK || len(s.Screen) != len(big) {
		t.Fatalf("read: ok %v len %d", r[1].OK, len(s.Screen))
	}
	if r[2].OK || r[2].Error == "" {
		t.Fatalf("unknown cmd: %+v", r[2])
	}
	if r[3].OK || !strings.Contains(r[3].Error, "bad request") {
		t.Fatalf("bad json: %+v", r[3])
	}
}

// Listen writes an owner-only socket and entry; List finds it; Close
// removes both; a stale entry is skipped and cleaned.
func TestRegistryLifecycle(t *testing.T) {
	setHome(t)
	s, err := Listen("/some/folder", func(r Request) Response { return Reply(r.Cmd) })
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" { // there the access list counts: TestOnlyTheOwnerConnects
		if fi, _ := os.Stat(s.entry.Socket); fi == nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode %v", fi)
		}
		if fi, _ := os.Stat(Dir()); fi.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode %v", fi.Mode())
		}
	}
	if es := List(); len(es) != 0 {
		t.Fatalf("listed before Publish: %+v", es)
	}
	if err := s.Publish("abc123", "my-name"); err != nil {
		t.Fatal(err)
	}
	es := List()
	if len(es) != 1 || es[0].Session != "abc123" || es[0].Name != "my-name" || es[0].Folder != "/some/folder" {
		t.Fatalf("list %+v", es)
	}
	r, err := Call(es[0].Socket, Request{Cmd: "ping"}, time.Second)
	if err != nil || string(r.Data) != `"ping"` {
		t.Fatalf("call %+v %v", r, err)
	}
	stale := filepath.Join(Dir(), "ui-999999999.json")
	b, _ := json.Marshal(Entry{PID: 999999999, Socket: filepath.Join(Dir(), "ui-999999999.sock")})
	os.WriteFile(stale, b, 0o600)
	if es := List(); len(es) != 1 {
		t.Fatalf("stale entry listed: %+v", es)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale entry not removed")
	}
	s.Close()
	if left, _ := filepath.Glob(filepath.Join(Dir(), "ui-*")); len(left) > 0 {
		t.Fatalf("left behind %v", left)
	}
}

func TestPickTarget(t *testing.T) {
	all := []Entry{
		{PID: 1, Folder: "/a", Session: "s-1111aaaa", Name: "alpha"},
		{PID: 2, Folder: "/b", Session: "s-2222bbbb", Name: "beta"},
		{PID: 3, Folder: "/b", Session: "s-2233cccc", Name: "alphabet"},
	}
	cases := []struct {
		o    opts
		want int // pid, 0 = error
	}{
		{opts{pid: 2}, 2},
		{opts{pid: 9}, 0},
		{opts{session: "beta"}, 2},
		{opts{session: "alpha"}, 1},      // exact name beats the prefix match "alphabet"
		{opts{session: "alphab"}, 3},     // name prefix
		{opts{session: "s-1111"}, 1},     // id prefix
		{opts{session: "s-22"}, 0},       // ambiguous id prefix
		{opts{session: "s-2233cccc"}, 3}, // full id
		{opts{session: "nobody"}, 0},
		{opts{pid: 1, session: "beta"}, 1}, // --pid first
		{opts{session: "beta", dir: "/a"}, 2},
		{opts{dir: "/a"}, 1},
		{opts{dir: "/b"}, 0}, // two in /b
		{opts{dir: "/c"}, 0},
	}
	for _, c := range cases {
		e, err := pick(c.o, all)
		if c.want == 0 {
			if err == nil {
				t.Errorf("%+v: picked %d, want an error", c.o, e.PID)
			}
			continue
		}
		if err != nil || e.PID != c.want {
			t.Errorf("%+v: got %d %v, want %d", c.o, e.PID, err, c.want)
		}
	}
	_, err := pick(opts{dir: "/b"}, all)
	if err == nil || !strings.Contains(err.Error(), "--pid 2") || !strings.Contains(err.Error(), "--pid 3") {
		t.Fatalf("ambiguous error should list candidates: %v", err)
	}
}

func TestParseFlags(t *testing.T) {
	o, err := parse([]string{"--pid", "7", "wait", "idle", "--timeout=5s", "--json"})
	if err != nil || o.pid != 7 || o.timeout != 5*time.Second || !o.json || strings.Join(o.args, " ") != "wait idle" {
		t.Fatalf("%+v %v", o, err)
	}
	o, _ = parse([]string{"send", "--", "--not-a-flag", "x"})
	if strings.Join(o.args, " ") != "send --not-a-flag x" {
		t.Fatalf("args %q", o.args)
	}
	if _, err := parse([]string{"--bogus"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestExitCodes(t *testing.T) {
	setHome(t)
	var out, errOut strings.Builder
	if c := run([]string{"read"}, &out, &errOut); c != exitUsage {
		t.Fatalf("no target: exit %d", c)
	}
	if c := run([]string{"frobnicate"}, &out, &errOut); c != exitUsage {
		t.Fatalf("unknown command: exit %d", c)
	}
	oldUI := func(state string) func(Request) (json.RawMessage, error) { // no wait request before v0.1.9
		return func(r Request) (json.RawMessage, error) {
			if r.Cmd == "wait" {
				return nil, errors.New(`unknown command "wait"`)
			}
			return json.RawMessage(state), nil
		}
	}
	calls := 0
	busy := func(r Request) (json.RawMessage, error) { calls++; return oldUI(`{"state":"working"}`)(r) }
	if c := wait("idle", 300*time.Millisecond, busy, &errOut); c != exitTimeout || calls < 2 {
		t.Fatalf("wait timeout: exit %d calls %d", c, calls)
	}
	ok := oldUI(`{"state":"idle","queue":[]}`)
	for _, cond := range []string{"idle", "queue-empty"} {
		if c := wait(cond, time.Second, ok, &errOut); c != exitOK {
			t.Fatalf("wait %s: exit %d", cond, c)
		}
	}
}
