package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/term/internal/ctl"
)

// addEntries registers n UIs that do not answer: hung ones accept a
// connection and stay silent (their process, this one, is alive); dead ones
// are what a crash leaves behind, a socket file nobody listens on. The
// entry files are named after made-up pids from first on.
func addEntries(t *testing.T, home string, first, n int, hung bool) {
	t.Helper()
	run := filepath.Join(home, ".karya", "run")
	os.MkdirAll(run, 0o700)
	for i := range n {
		pid := first + i
		sock := filepath.Join(run, "ui-"+strconv.Itoa(pid)+".sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		e := ctl.Entry{PID: pid, Folder: filepath.Join(home, "gone"), Started: time.Now(), Socket: sock}
		if hung {
			e.PID = os.Getpid()
			t.Cleanup(func() { ln.Close() })
		} else {
			ln.(*net.UnixListener).SetUnlinkOnClose(false)
			ln.Close()
		}
		b, _ := json.Marshal(e)
		if err := os.WriteFile(filepath.Join(run, "ui-"+strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// noPID is above any pid macOS, Linux or Windows hands out in practice.
const noPID = 2_000_000_000

// TestCtlTiming prints how long each ctl command takes, as a process a
// script would start. It needs KARYA_E2E_TIMING=<runs per command>;
// KARYA_E2E_BIN picks the build to measure.
func TestCtlTiming(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("KARYA_E2E_TIMING"))
	if n < 1 {
		t.Skip("set KARYA_E2E_TIMING=20 to measure")
	}
	r := startTUI(t, config(t, fakeHTTP(t).URL+"/v1"), "fakehttp/m1", "timing")
	row := func(name string, ds []time.Duration) {
		slices.Sort(ds)
		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		fmt.Printf("TIMING\t%s\t%.1f\t%.1f\t%.1f\n", name, ms(ds[0]), ms(ds[len(ds)/2]), ms(ds[(len(ds)*95-1)/100]))
	}
	// measure times n runs of the command; prep readies each and is not timed.
	measure := func(name string, n int, prep func(i int), args ...string) {
		var ds []time.Duration
		for i := range n {
			if prep != nil {
				prep(i)
			}
			t0 := time.Now()
			r.must(args...)
			ds = append(ds, time.Since(t0))
		}
		row(name, ds)
	}
	var ds []time.Duration
	for range n {
		t0 := time.Now()
		if err := exec.Command(r.e.bin, "--version").Run(); err != nil {
			t.Fatal(err)
		}
		ds = append(ds, time.Since(t0))
	}
	row("karya --version", ds)

	idle := func(int) { r.must("wait", "idle", "--timeout", "30s") }
	measure("send TEXT", n, idle, "send", "hello there")
	idle(0)
	for _, c := range []string{"list", "list --json", "status", "status --json", "commands", "read", "read --json --lines 20", "session --json", "menu", "queue list", "wait idle", "type x", "key backspace"} {
		measure(c, n, nil, strings.Fields(c)...)
	}
	for range n { // what "type x" left behind
		r.must("key", "backspace")
	}
	esc := func(int) { r.must("key", "esc") }
	measure("select (model picker)", n, func(int) { r.must("send", "/models"); r.must("wait", "menu") }, "select", "m1")
	measure("wait menu (after /theme)", n, func(i int) { esc(i); r.must("send", "/theme") }, "wait", "menu")
	esc(0)
	ask := func(int) { idle(0); r.must("send", "RUN:echo x"); r.must("wait", "asking", "--timeout", "30s") }
	measure("deny", n, ask, "deny")
	measure("approve", n, ask, "approve")
	idle(0)

	// How soon a waiting ctl returns once its text is on the screen.
	sock := r.list()[0].Socket
	call := func(cmd, arg string) {
		if res, err := ctl.Call(sock, ctl.Request{Cmd: cmd, Arg: arg}, 10*time.Second); err != nil || !res.OK {
			t.Fatalf("%s %s: %v %s", cmd, arg, err, res.Error)
		}
	}
	ds = nil
	for i := range n {
		mark := fmt.Sprintf("mark%03d", i)
		w := exec.Command(r.e.bin, "ctl", "wait", "text:"+mark, "--timeout", "20s")
		w.Dir, w.Env = r.dir, r.e.vars
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(400*time.Millisecond + time.Duration(i*17%150)*time.Millisecond)
		call("type", mark)
		t0 := time.Now()
		if err := w.Wait(); err != nil {
			t.Fatal(err)
		}
		ds = append(ds, time.Since(t0))
		for range mark {
			call("key", "backspace")
		}
	}
	row("wait text: reaction", ds)

	// How soon a rename is in the registry, which list and --session read.
	ds = nil
	for i := range n {
		name := fmt.Sprintf("renamed%03d", i)
		call("send", "/name "+name)
		t0 := time.Now()
		for !strings.Contains(entryText(sock), name) {
			if time.Since(t0) > 10*time.Second {
				t.Fatal("the registry never got the new name")
			}
			time.Sleep(time.Millisecond)
		}
		ds = append(ds, time.Since(t0))
	}
	row("rename reaches the registry", ds)

	addEntries(t, r.e.home, noPID, 20, false)
	measure("status, 20 crashed UIs, first run", 1, nil, "status")
	measure("status, after that", n, nil, "status")
	addEntries(t, r.e.home, noPID, 3, true)
	measure("status, 3 hung UIs", min(n, 10), nil, "status")
	measure("list, 3 hung UIs", 2, nil, "list")
}

// entryText is the registry entry next to a socket.
func entryText(sock string) string {
	b, _ := os.ReadFile(strings.TrimSuffix(sock, ".sock") + ".json")
	return string(b)
}
