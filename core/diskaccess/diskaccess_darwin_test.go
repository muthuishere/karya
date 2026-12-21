package diskaccess

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func pathErr(e error) error { return &fs.PathError{Op: "open", Path: "x", Err: e} }

func TestProbe(t *testing.T) {
	for _, c := range []struct {
		name string
		errs []error
		want Status
	}{
		{"opens", []error{nil}, Granted},
		{"macOS refuses", []error{pathErr(syscall.EPERM)}, Denied},
		{"missing, then refused", []error{pathErr(syscall.ENOENT), pathErr(syscall.EPERM)}, Denied},
		{"file permissions, then opens", []error{pathErr(syscall.EACCES), nil}, Granted},
		{"file permissions only", []error{pathErr(syscall.EACCES)}, Unknown},
		{"missing only", []error{pathErr(syscall.ENOENT)}, Unknown},
		{"odd error", []error{errors.New("odd")}, Unknown},
		{"nothing to try", nil, Unknown},
	} {
		i := 0
		r := probe(make([]string, len(c.errs)), func(string) error { i++; return c.errs[i-1] })
		if r.Status != c.want {
			t.Errorf("%s: %+v, want %s", c.name, r, c.want)
		}
		if (r.Status == Unknown) != (r.Detail != "") {
			t.Errorf("%s: detail %q with status %s", c.name, r.Detail, r.Status)
		}
	}
}

// The files to open are the account's own, whatever $HOME says.
func TestProtectedFilesIgnoreHOME(t *testing.T) {
	t.Setenv("HOME", "/nowhere")
	fs := protectedFiles()
	if len(fs) != 2 || strings.HasPrefix(fs[0], "/nowhere") || fs[1] != "/Library/Application Support/com.apple.TCC/TCC.db" {
		t.Fatalf("got %q", fs)
	}
}

// Whatever this machine answers, the answer names a real program: the lookup
// works without cgo and against the running macOS.
func TestCheckNamesTheApp(t *testing.T) {
	r := Check()
	if r.Status == NotApplicable {
		t.Fatalf("got %+v on macOS", r)
	}
	if r.App == "" {
		t.Skip("this macOS does not name the responsible app")
	}
	if !filepath.IsAbs(r.App) {
		t.Fatalf("app = %q", r.App)
	}
	if _, err := os.Stat(r.App); err != nil {
		t.Logf("the responsible app is gone from disk: %v", err)
	}
}

func TestResponsiblePathOfNoProcess(t *testing.T) {
	if p := responsiblePath(-1); p != "" {
		t.Fatalf("got %q for a pid that can't exist", p)
	}
}

func TestRequirementSurvives(t *testing.T) {
	for _, c := range []struct {
		out             string
		survives, known bool
	}{
		{"Executable=/x\n# designated => cdhash H\"04\"\n", false, true},
		{"designated => identifier \"io.x\" and certificate root = H\"ae\"\n", true, true},
		{"x: code object is not signed at all\n", false, false},
	} {
		if s, k := requirementSurvives(c.out); s != c.survives || k != c.known {
			t.Errorf("%q: %v %v", c.out, s, k)
		}
	}
}
