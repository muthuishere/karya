package diskaccess

import (
	"runtime"
	"testing"
)

func TestBundle(t *testing.T) {
	for in, want := range map[string]string{
		"/Applications/Term.app/Contents/MacOS/term":                  "/Applications/Term.app",
		"/Applications/A.app/Contents/Helpers/B.app/Contents/MacOS/b": "/Applications/A.app",
		"/usr/local/bin/mux": "/usr/local/bin/mux",
		"":                   "",
	} {
		if got := Bundle(in); got != want {
			t.Errorf("Bundle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckElsewhereIsNotApplicable(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS has a real check")
	}
	if r := Check(); r.Status != NotApplicable || r.App != "" {
		t.Fatalf("got %+v", r)
	}
}
