package names

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Dead holders' claims are not listed as live and are taken over; a claim
// file that is corrupt or names no process is taken over too.
func TestStaleAndCorruptClaims(t *testing.T) {
	setup(t, map[int]bool{200: true})
	Acquire("old", 100, "s1", "") // 100 is dead
	if live, _ := Live(); len(live) != 0 {
		t.Fatalf("dead claim listed: %+v", live)
	}
	dir, _ := Dir()
	os.WriteFile(path(dir, "broken"), []byte("{nope"), 0o600)
	os.WriteFile(path(dir, "nopid"), []byte("{}"), 0o600)
	// An unreadable claim is only taken over once it is not being written.
	if r, _ := Acquire("broken", 200, "s2", ""); r.Name != "broken-2" {
		t.Fatalf("fresh unreadable claim taken over: %+v", r)
	}
	Release("broken-2", 200)
	old := time.Now().Add(-time.Minute)
	os.Chtimes(path(dir, "broken"), old, old)
	for _, n := range []string{"old", "broken", "nopid"} {
		r, err := Acquire(n, 200, "s2", "")
		if err != nil || r.Name != n || r.Outcome != Superseded {
			t.Errorf("%s: %+v %v", n, r, err)
		}
	}
	if live, _ := Live(); len(live) != 3 {
		t.Fatalf("live %d", len(live))
	}
}

// name-2 itself held: the next free variant is used; the variants of a
// yielded name count up, and a released variant is reused.
func TestVariantsCountUp(t *testing.T) {
	setup(t, map[int]bool{1: true, 2: true, 3: true, 4: true})
	got := []string{}
	for pid := 1; pid <= 3; pid++ {
		r, err := Acquire("api", pid, fmt.Sprint("s", pid), "")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, r.Name)
	}
	if strings.Join(got, ",") != "api,api-2,api-3" {
		t.Fatalf("got %v", got)
	}
	Release("api-2", 2)
	if r, _ := Acquire("api", 4, "s4", ""); r.Name != "api-2" || r.Outcome != Yielded {
		t.Fatalf("reuse: %+v", r)
	}
	// Asking for a variant name directly that is free.
	if r, _ := Acquire("api-9", 4, "s4", ""); r.Name != "api-9" || r.Outcome != Acquired {
		t.Fatalf("direct variant: %+v", r)
	}
}

// After maxTries held variants, Acquire fails instead of looping.
func TestAllVariantsHeld(t *testing.T) {
	live := map[int]bool{}
	for i := 1; i <= maxTries+1; i++ {
		live[i] = true
	}
	setup(t, live)
	for i := 1; i <= maxTries; i++ {
		if _, err := Acquire("busy", i, fmt.Sprint("s", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Acquire("busy", maxTries+1, "x", ""); err == nil || !strings.Contains(err.Error(), "no free variant") {
		t.Fatalf("err %v", err)
	}
}

// Unicode names: case folding and whitespace make one key; emoji and very
// long names work; the claim file name is safe whatever the name holds.
func TestUnicodeAndOddNames(t *testing.T) {
	setup(t, map[int]bool{1: true, 2: true})
	for _, n := range []string{"ÄRGER fix", "🚀 launch", strings.Repeat("長", 500), "../../etc/passwd", "a/b\\c:d*?"} {
		r, err := Acquire(n, 1, "s1", "")
		if err != nil || r.Name != Normalize(n) {
			t.Fatalf("%q: %+v %v", n, r, err)
		}
	}
	if r, _ := Acquire("ärger   FIX", 2, "s2", ""); r.Outcome != Yielded || r.Name != "ärger FIX-2" {
		t.Fatalf("fold: %+v", r)
	}
	dir, _ := Dir()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.ContainsAny(e.Name(), "/\\") || !strings.HasSuffix(e.Name(), ".json") {
			t.Fatalf("claim file %q", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "..", "etc")); err == nil {
		t.Fatal("name escaped the claims folder")
	}
}

// Many terminals asking at once for the same name each get a distinct one.
func TestConcurrentAcquireDistinct(t *testing.T) {
	live := map[int]bool{}
	for i := 1; i <= 20; i++ {
		live[i] = true
	}
	setup(t, live)
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	for i := 1; i <= 20; i++ {
		wg.Add(1)
		go func(pid int) {
			defer wg.Done()
			r, err := Acquire("race", pid, fmt.Sprint("s", pid), "")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			got = append(got, r.Name)
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	sort.Strings(got)
	for i := 1; i < len(got); i++ {
		if got[i] == got[i-1] {
			t.Fatalf("duplicate name %q in %v", got[i], got)
		}
	}
	if len(got) != 20 {
		t.Fatalf("got %d names", len(got))
	}
}

// Release of a name never claimed, an empty name, or another case of the
// held name.
func TestReleaseEdges(t *testing.T) {
	setup(t, map[int]bool{1: true, 2: true})
	Release("never", 1)
	Release("  ", 1)
	Acquire("Mixed Case", 1, "s", "")
	Release("mixed   case", 1) // same key
	if r, _ := Acquire("Mixed Case", 2, "t", ""); r.Outcome != Acquired {
		t.Fatalf("release by another spelling did not free it: %+v", r)
	}
}

// Without a runtime dir there is nothing to list.
func TestLiveEmpty(t *testing.T) {
	setup(t, nil)
	if l, err := Live(); err != nil || len(l) != 0 {
		t.Fatalf("%v %v", l, err)
	}
}

func TestMessages(t *testing.T) {
	if m := (Result{Name: "a", Asked: "a", Outcome: Superseded}).Message(); m != "Session renamed to: a" {
		t.Fatal(m)
	}
}
