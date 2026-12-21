package client

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// A command the background server runs must share the server's console. A
// server without one made Windows open a new console, and on Windows 11 a
// Terminal window, for every command.
func TestDetachedServerSharesItsConsole(t *testing.T) {
	const step = "KARYA_TEST_CONSOLE"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := os.Getenv(step + "_OUT")
	switch os.Getenv(step) {
	case "server":
		cmd := exec.Command(exe, "-test.run", "^TestDetachedServerSharesItsConsole$")
		cmd.Env = append(os.Environ(), step+"=command")
		if b, err := cmd.CombinedOutput(); err != nil {
			os.WriteFile(out, []byte(fmt.Sprintf("%v %s", err, b)), 0o600)
		}
		return
	case "command":
		var pids [8]uint32
		n, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
		os.WriteFile(out+".tmp", []byte(fmt.Sprintf("%d processes on the console, %v", n, err)), 0o600)
		os.Rename(out+".tmp", out)
		return
	}
	out = filepath.Join(t.TempDir(), "out.txt")
	cmd := exec.Command(exe, "-test.run", "^TestDetachedServerSharesItsConsole$")
	cmd.Env = append(os.Environ(), step+"=server", step+"_OUT="+out)
	Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(out); err == nil {
			if !strings.HasPrefix(string(b), "2 processes") {
				t.Fatalf("the command has a console of its own: %s", b)
			}
			return
		}
	}
	t.Fatal("no answer from the command")
}
