package e2e

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ptyProc is a program under a pseudo-terminal of 40 rows and 120 columns.
type ptyProc struct {
	done chan struct{} // closed when it has exited
	keys io.Writer     // its keyboard
	kill func()        // ends it, if it still runs, and waits
	// hangup closes the terminal under the program, as closing its window does.
	hangup func()
	resize func(cols, rows int) // nil where the harness cannot
}

// startPTY runs argv under a ConPTY, the console Windows Terminal uses.
func startPTY(t *testing.T, dir string, env []string, argv ...string) *ptyProc {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("conpty:", err)
		}
	}
	var inR, inW, outR, outW, con windows.Handle
	must(windows.CreatePipe(&inR, &inW, nil, 0))
	must(windows.CreatePipe(&outR, &outW, nil, 0))
	must(windows.CreatePseudoConsole(windows.Coord{X: 120, Y: 40}, inR, outW, 0, &con))
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	out := os.NewFile(uintptr(outR), "conpty")
	go io.Copy(io.Discard, out) // an unread screen would block the program

	attrs, err := windows.NewProcThreadAttributeList(1)
	must(err)
	defer attrs.Delete()
	must(attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&con)), unsafe.Sizeof(con)))
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES // null handles: the console's, not this test's redirected ones
	line, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	cwd, _ := windows.UTF16PtrFromString(dir)
	last := map[string]int{} // of a variable given twice the last one counts, as with exec.Cmd
	for i, v := range env {
		k, _, _ := strings.Cut(v, "=")
		last[strings.ToUpper(k)] = i
	}
	var vars []string
	for i, v := range env {
		if k, _, _ := strings.Cut(v, "="); last[strings.ToUpper(k)] == i {
			vars = append(vars, v)
		}
	}
	block := utf16.Encode([]rune(strings.Join(vars, "\x00") + "\x00\x00"))
	var pi windows.ProcessInformation
	must(windows.CreateProcess(nil, line, nil, nil, false,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, &block[0], cwd, &si.StartupInfo, &pi))
	windows.CloseHandle(pi.Thread)

	in := os.NewFile(uintptr(inW), "conpty input")
	p := &ptyProc{done: make(chan struct{}), keys: in}
	go func() { windows.WaitForSingleObject(pi.Process, windows.INFINITE); close(p.done) }()
	closeCon := sync.OnceFunc(func() { windows.ClosePseudoConsole(con) })
	p.hangup = func() {
		closeCon()
		<-p.done
	}
	p.resize = func(cols, rows int) {
		if err := windows.ResizePseudoConsole(con, windows.Coord{X: int16(cols), Y: int16(rows)}); err != nil {
			t.Fatal("conpty:", err)
		}
	}
	var once sync.Once
	p.kill = func() {
		once.Do(func() {
			windows.TerminateProcess(pi.Process, 1)
			<-p.done
			closeCon()
			in.Close()
			windows.CloseHandle(pi.Process)
			out.Close()
		})
	}
	return p
}

// sleep3 is a shell command of about 3 seconds.
const sleep3 = "ping -n 4 127.0.0.1 >nul"

// shortTemp is where a HOME goes; "" is the user's temp folder.
const shortTemp = ""

func pidAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

func killPID(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		p.Kill()
		p.Release()
	}
}

func endPID(pid int) { killPID(pid) } // Windows has no SIGTERM
