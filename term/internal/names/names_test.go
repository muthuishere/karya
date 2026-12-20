package names

import (
	"os"
	"testing"
)

func setup(t *testing.T, live map[int]bool) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	old := alive
	alive = func(pid int) bool { return live[pid] }
	t.Cleanup(func() { alive = old })
}

func TestTwoLiveSessionsGetDistinctNames(t *testing.T) {
	setup(t, map[int]bool{100: true, 200: true})
	a, err := Acquire("fix login", 100, "s1", "/a")
	if err != nil || a.Name != "fix login" || a.Outcome != Acquired {
		t.Fatalf("first: %+v %v", a, err)
	}
	b, err := Acquire("Fix  Login", 200, "s2", "/b") // same name, other case and spacing
	if err != nil || b.Name != "Fix Login-2" || b.Outcome != Yielded {
		t.Fatalf("second: %+v %v", b, err)
	}
	if got := b.Message(); got != `Session renamed to: Fix Login-2 ("Fix Login" is held by another live session on this machine)` {
		t.Fatalf("message: %s", got)
	}
	c, _ := Acquire("fix login", 100, "s1", "/a") // the holder again: refresh, not a new name
	if c.Name != "fix login" || c.Outcome != Acquired {
		t.Fatalf("refresh: %+v", c)
	}
	live, _ := Live()
	if len(live) != 2 {
		t.Fatalf("live claims = %d, want 2", len(live))
	}
}

func TestDeadHolderIsSuperseded(t *testing.T) {
	setup(t, map[int]bool{200: true})
	if _, err := Acquire("deploy", 100, "s1", ""); err != nil { // 100 is not alive
		t.Fatal(err)
	}
	r, err := Acquire("deploy", 200, "s2", "")
	if err != nil || r.Name != "deploy" || r.Outcome != Superseded {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSameSessionOtherTerminalSharesName(t *testing.T) {
	setup(t, map[int]bool{100: true, 200: true})
	Acquire("review", 100, "s1", "")
	r, _ := Acquire("review", 200, "s1", "")
	if r.Name != "review" || r.Outcome != Acquired {
		t.Fatalf("%+v", r)
	}
}

func TestReleaseOnlyByHolder(t *testing.T) {
	setup(t, map[int]bool{100: true, 200: true})
	Acquire("x", 100, "s1", "")
	Release("x", 200)
	if r, _ := Acquire("x", 200, "s2", ""); r.Outcome != Yielded {
		t.Fatalf("released by a non-holder: %+v", r)
	}
	Release("x", 100)
	if r, _ := Acquire("x", 300, "s3", ""); r.Name != "x" || r.Outcome != Acquired {
		t.Fatalf("after release: %+v", r)
	}
}

func TestEmptyName(t *testing.T) {
	setup(t, nil)
	if _, err := Acquire("  ", 1, "", ""); err == nil {
		t.Fatal("empty name accepted")
	}
}

func TestRealProcessAlive(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Fatal("this process reported dead")
	}
	if processAlive(-1) {
		t.Fatal("pid -1 reported alive")
	}
}
