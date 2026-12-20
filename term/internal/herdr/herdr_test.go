package herdr

import (
	"strings"
	"sync"
	"testing"
)

func TestReportsInOrderSkipsRepeatsAndReleases(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	r := newReporter("herdr", "p7", "karya", []string{"karya-term", "--resume"}, func(_ string, a ...string) error {
		mu.Lock()
		calls = append(calls, strings.Join(a, " "))
		mu.Unlock()
		return nil
	})
	r.State(Idle, "", "")
	r.State(Working, "s1", "")
	r.State(Working, "s1", "") // repeat: skipped
	r.State(Blocked, "s1", "run bash?")
	r.State(Idle, "s1", "")
	r.Release()
	want := []string{
		"pane report-agent --source karya --agent karya --state idle --seq 1 p7",
		"pane report-agent --source karya --agent karya --state working --seq 2 --agent-session-id s1 p7 -- karya-term --resume s1",
		"pane report-agent --source karya --agent karya --state blocked --seq 3 --message run bash? --agent-session-id s1 p7",
		"pane report-agent --source karya --agent karya --state idle --seq 4 --agent-session-id s1 p7",
		"pane release-agent --source karya --agent karya --seq 5 p7",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
}

func TestNilOutsideHerdr(t *testing.T) {
	t.Setenv("HERDR_ENV", "")
	r := New("karya", nil)
	if r != nil {
		t.Fatal("reporter outside herdr")
	}
	r.State(Working, "s", "") // no-op on nil
	r.Release()
}
