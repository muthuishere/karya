package ctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain also is the UI that crashes in TestCrashedUIIsCleaned.
func TestMain(m *testing.M) {
	if os.Getenv("KARYA_TEST_HELPER") != "" {
		helper()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper() {
	switch os.Getenv("KARYA_TEST_HELPER") {
	case "ui": // listed, then killed
		s, err := Listen("/crash", func(Request) Response { return Reply(nil) })
		if err == nil {
			err = s.Publish("crash", "")
		}
		fmt.Println("up", err)
		time.Sleep(time.Minute)
	case "unlisted": // killed before it is listed
		_, err := Listen("/crash", nil)
		fmt.Println("up", err)
		time.Sleep(time.Minute)
	case "dial":
		c, err := Dial(os.Getenv("KARYA_TEST_SOCK"))
		if err != nil {
			fmt.Println("refused:", err)
			return
		}
		c.Close()
		fmt.Println("connected")
	}
}

// setHome gives the test a home folder short enough for a socket path.
func setHome(t *testing.T) string {
	t.Helper()
	base := ""
	if os.PathSeparator == '/' {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "kct")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	useHome(t, home)
	return home
}

func useHome(t *testing.T, home string) {
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func startUI(t *testing.T, folder string, handle func(Request) Response) *Server {
	t.Helper()
	s, err := Listen(folder, handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Publish("sess", "name"); err != nil {
		t.Fatal(err)
	}
	return s
}

// crash starts this test binary as a UI, waits until it is up, and kills it.
func crash(t *testing.T, kind string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "KARYA_TEST_HELPER="+kind)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 200)
	n, _ := out.Read(b)
	cmd.Process.Kill()
	cmd.Wait()
	if got := string(b[:n]); !strings.HasPrefix(got, "up <nil>") {
		t.Fatalf("helper: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(Dir(), "ui-*.sock")); len(left) == 0 {
		t.Fatal("the killed UI left no socket: nothing to test")
	}
}

// hang registers n UIs whose process is alive but which never answer.
func hang(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		sock := filepath.Join(Dir(), "ui-"+strconv.Itoa(900000000+i)+".sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		b, _ := json.Marshal(Entry{PID: os.Getpid(), Folder: "/hung", Socket: sock})
		os.WriteFile(strings.TrimSuffix(sock, ".sock")+".json", b, 0o600)
	}
}

func TestCrashedUIIsCleaned(t *testing.T) {
	setHome(t)
	crash(t, "ui")
	if es := List(); len(es) != 0 {
		t.Fatalf("a crashed UI is listed: %+v", es)
	}
	if left, _ := filepath.Glob(filepath.Join(Dir(), "ui-*")); len(left) != 0 {
		t.Fatalf("list left %v", left)
	}
	crash(t, "unlisted")
	startUI(t, "/f", nil)
	if left, _ := filepath.Glob(filepath.Join(Dir(), "ui-*")); len(left) != 2 {
		t.Fatalf("the next UI left the unlisted one's socket: %v", left)
	}
}

// Hung UIs cost list its one bounded wait, however many there are, and cost
// a command for another UI nothing.
func TestHungUIsDoNotSlowOthers(t *testing.T) {
	setHome(t)
	startUI(t, "/live", func(r Request) Response { return Reply(State{State: "idle", Model: "m1"}) })
	hang(t, 6)
	run := func(limit time.Duration, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		t0 := time.Now()
		if code := run(args, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d %s", args, code, errOut.String())
		}
		if d := time.Since(t0); d > limit {
			t.Errorf("%v took %v", args, d)
		}
		return out.String()
	}
	run(listWait/2, "--session", "sess", "status")
	out := run(2*listWait, "list")
	if strings.Count(out, "/hung") != 6 || !strings.Contains(out, "idle") {
		t.Fatalf("list:\n%s", out)
	}
}

// A reader that has the entry open must not lose a rename: Windows refuses
// to replace an open file.
func TestPublishWhileEntryIsRead(t *testing.T) {
	setHome(t)
	s := startUI(t, "/f", nil)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if f, err := os.Open(s.file); err == nil {
				time.Sleep(3 * time.Millisecond)
				f.Close()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	missed := 0
	for i := range 60 {
		name := "n" + strconv.Itoa(i)
		if err := s.Publish("sess", name); err != nil {
			t.Fatal(err)
		}
		if es := List(); len(es) != 1 || es[0].Name != name {
			missed++
		}
	}
	close(stop)
	<-done
	if missed > 0 {
		t.Fatalf("%d of 60 names were not in the list right after Publish", missed)
	}
	f, err := os.Open(s.file)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(20*time.Millisecond, func() { f.Close() })
	s.Close()
	if left, _ := filepath.Glob(filepath.Join(Dir(), "ui-*")); len(left) > 0 {
		t.Fatalf("left behind %v", left)
	}
}

// A home folder too long for a socket path still gets a working, private
// socket.
func TestLongHome(t *testing.T) {
	home := filepath.Join(setHome(t), strings.Repeat("long-folder-name-", 6), "u")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	useHome(t, home)
	s := startUI(t, "/f", func(r Request) Response { return Reply(r.Cmd) })
	t.Cleanup(func() { os.Remove(filepath.Dir(s.entry.Socket)) })
	if strings.HasPrefix(s.entry.Socket, home) {
		t.Fatalf("socket %s: this home is not long enough to test anything", s.entry.Socket)
	}
	es := List()
	if len(es) != 1 {
		t.Fatalf("list %+v", es)
	}
	if r, err := Call(es[0].Socket, Request{Cmd: "ping"}, time.Second); err != nil || string(r.Data) != `"ping"` {
		t.Fatalf("call %+v %v", r, err)
	}
	s.Close()
	if _, err := os.Lstat(s.entry.Socket); err == nil {
		t.Fatal("the socket was left behind")
	}
}

// The answer to a request that ends the UI arrives before the socket goes.
func TestCloseLetsAnswersOut(t *testing.T) {
	setHome(t)
	for range 20 {
		started := make(chan struct{})
		s := startUI(t, "/f", func(Request) Response {
			close(started)
			time.Sleep(5 * time.Millisecond)
			return Reply("bye")
		})
		go func() { <-started; s.Close() }()
		if r, err := Call(s.entry.Socket, Request{Cmd: "key"}, 2*time.Second); err != nil || !r.OK {
			t.Fatalf("answer lost: %+v %v", r, err)
		}
		s.Close()
	}
}

// wait asks the UI to answer when the condition holds; an older UI, which
// does not know the request, is polled.
func TestWaitNewAndOldUI(t *testing.T) {
	setHome(t)
	var met time.Time
	for _, old := range []bool{false, true} {
		t0 := time.Now()
		s := startUI(t, "/f", func(r Request) Response {
			if r.Cmd == "wait" {
				if old {
					return Fail(fmt.Errorf("unknown command %q", r.Cmd))
				}
				time.Sleep(100 * time.Millisecond)
				met = time.Now()
				return Reply(Waited{Met: true})
			}
			if time.Since(t0) > 100*time.Millisecond {
				return Reply(State{State: "idle"})
			}
			return Reply(State{State: "working"})
		})
		var out, errOut bytes.Buffer
		if code := run([]string{"--pid", strconv.Itoa(os.Getpid()), "wait", "idle", "--timeout", "5s"}, &out, &errOut); code != 0 {
			t.Fatalf("old %v: exit %d %s", old, code, errOut.String())
		}
		if late := time.Since(met); !old && late > 50*time.Millisecond {
			t.Errorf("wait returned %v after the condition held", late)
		}
		s.Close()
	}
	s := startUI(t, "/f", func(r Request) Response {
		time.Sleep(time.Duration(r.WaitMS) * time.Millisecond)
		return Reply(Waited{})
	})
	defer s.Close()
	var out, errOut bytes.Buffer
	t0 := time.Now()
	if code := run([]string{"--session", "sess", "wait", "idle", "--timeout", "80ms"}, &out, &errOut); code != exitTimeout {
		t.Fatalf("exit %d %s", code, errOut.String())
	}
	if d := time.Since(t0); d < 80*time.Millisecond || d > time.Second {
		t.Errorf("timed out after %v", d)
	}
}
