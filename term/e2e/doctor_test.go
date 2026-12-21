//go:build !windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

type doctorReport struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Folder  string `json:"folder"`
	Checks  []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
		Fix    string `json:"fix"`
		App    string `json:"app"`
	} `json:"checks"`
}

func (r doctorReport) status(name string) (status, detail string) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c.Status, c.Detail
		}
	}
	return "", ""
}

// doctor runs karya doctor --json in dir. The disk checks depend on what this
// machine granted, so the exit code is only held to agree with "ok".
func (e *env) doctor(dir string) doctorReport {
	e.t.Helper()
	out, errs, code := e.exe(dir, 20*time.Second, nil, "", "doctor", "--json")
	var r doctorReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		e.t.Fatalf("not JSON (exit %d): %v\n%s\n%s", code, err, out, errs)
	}
	if want := map[bool]int{true: 0, false: 1}[r.OK]; code != want {
		e.t.Fatalf("exit %d with ok=%v", code, r.OK)
	}
	if strings.Contains(out+errs, "fake-local-key") {
		e.t.Fatalf("a key value was printed:\n%s%s", out, errs)
	}
	return r
}

// TestDoctorRealBinary: the shipping binary reports on a folder without
// starting a server, then answers from inside the running one, and leaves a
// server alone even when its binary is newer on disk (every other client
// restarts such a server).
func TestDoctorRealBinary(t *testing.T) {
	http := fakeHTTP(t)
	e := newEnv(t, config(t, http.URL))
	e.vars = append(e.vars, "KARYA_NO_SEC=1", "KARYA_MODEL=fakehttp/m1")
	dir, _ := filepath.EvalSymlinks(t.TempDir())

	r := e.doctor(dir)
	if s, d := r.status("server"); s != "ok" || !strings.Contains(d, "not running") {
		t.Fatalf("server = %s %q", s, d)
	}
	for _, name := range []string{"version", "disk_access", "server_disk_access", "providers", "mcp", "bash", "sockets"} {
		if s, _ := r.status(name); s == "" {
			t.Errorf("no %s check in %+v", name, r)
		}
	}
	if s, d := r.status("disk_access"); (runtime.GOOS == "darwin") == (s == "skip") {
		t.Errorf("disk_access = %s %q on %s", s, d, runtime.GOOS)
	}
	for _, reg := range []string{e.runtime, filepath.Join(dir, ".karya")} {
		if m, _ := filepath.Glob(filepath.Join(reg, "servers", "*")); len(m) > 0 {
			t.Fatalf("doctor started a server: %v", m)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".karya")); err == nil {
		t.Fatal("doctor wrote .karya into the folder")
	}

	srv := exec.Command(e.bin, "serve", "--dir", dir, "--idle", "0")
	srv.Env = e.vars
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Signal(syscall.SIGTERM); srv.Wait() })
	t.Setenv("KARYA_RUNTIME_DIR", e.runtime)
	for i := 0; ; i++ {
		if _, _, err := portfile.Read(dir); err == nil {
			break
		}
		if i == 200 {
			t.Fatal("server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	r = e.doctor(dir)
	if s, d := r.status("server"); s != "ok" || !strings.Contains(d, "running") || !strings.Contains(d, r.Version) {
		t.Fatalf("server = %s %q (doctor is %s)", s, d, r.Version)
	}

	// As after a rebuild: the binary on disk is newer than the server.
	info, p, _ := portfile.Read(dir)
	info.Built = info.Built.Add(-time.Hour)
	if _, err := portfile.Write(info); err != nil {
		t.Fatal(p, err)
	}
	r = e.doctor(dir)
	if s, d := r.status("server"); s != "warn" || !strings.Contains(d, "older build") {
		t.Fatalf("server = %s %q", s, d)
	}
	if syscall.Kill(srv.Process.Pid, 0) != nil {
		t.Fatal("doctor stopped the server")
	}
	if after, _, err := portfile.Read(dir); err != nil || after.PID != info.PID {
		t.Fatalf("doctor touched the port file: %+v %v", after, err)
	}
}

func TestDoctorUsage(t *testing.T) {
	e := newEnv(t, "{}")
	if _, errs, code := e.exe(t.TempDir(), 20*time.Second, nil, "", "doctor", "--nope"); code != 2 || !strings.Contains(errs, "karya doctor") {
		t.Fatalf("exit %d: %s", code, errs)
	}
}
