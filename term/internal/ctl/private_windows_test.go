package ctl

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stranger is this process's token with the user and Administrators turned
// off (they can only deny): files open to it as they do to another user of
// the machine.
func stranger(t *testing.T) syscall.Token {
	t.Helper()
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &tok); err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	off := []windows.SIDAndAttributes{{Sid: u.User.Sid}, {Sid: admins}}
	const disableMaxPrivilege = 1
	var out windows.Token
	r, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken").Call(
		uintptr(tok), disableMaxPrivilege, uintptr(len(off)), uintptr(unsafe.Pointer(&off[0])), 0, 0, 0, 0, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		t.Fatal("CreateRestrictedToken:", err)
	}
	t.Cleanup(func() { out.Close() })
	return syscall.Token(out)
}

// TestOnlyTheOwnerConnects: even when the home folder is open to everyone,
// another identity can neither connect to the socket nor read the entries.
func TestOnlyTheOwnerConnects(t *testing.T) {
	home := setHome(t)
	grant := func(path, who string) {
		t.Helper()
		if out, err := exec.Command("icacls", path, "/grant", who).CombinedOutput(); err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
	}
	const everyone = "*S-1-1-0:(OI)(CI)F"
	grant(home, everyone)
	// The helper is this test binary: a stranger must be able to start it.
	exe := filepath.Join(home, "helper.exe")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, b, 0o700); err != nil {
		t.Fatal(err)
	}
	s := startUI(t, "/f", func(Request) Response { return Reply(nil) })
	tok := stranger(t)
	try := func(tok syscall.Token) string {
		t.Helper()
		cmd := exec.Command(exe)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "KARYA_TEST_HELPER=dial", "KARYA_TEST_SOCK="+s.entry.Socket)
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: tok}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helper: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := try(0); got != "connected" {
		t.Fatalf("the owner: %s", got)
	}
	if got := try(tok); !strings.HasPrefix(got, "refused") {
		t.Errorf("a stranger: %s", got)
	}
	out, _ := exec.Command("icacls", Dir()).CombinedOutput()
	if n := strings.Count(string(out), ":("); n != 1 {
		t.Errorf("the access list should name only the owner:\n%s", out)
	}
	// The same stranger gets in once the folder is opened, so the refusal
	// above is the access list's doing.
	grant(Dir(), everyone)
	grant(s.entry.Socket, "*S-1-1-0:F")
	if got := try(tok); got != "connected" {
		t.Errorf("control: %s", got)
	}
}
