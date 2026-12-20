package prompt

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/internal/fakeserver"
	"github.com/muthuishere/karya/core/wire"
)

func runRW(t *testing.T, dir string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runRewind(context.Background(), append([]string{"--no-spawn", "--dir", dir}, args...), &out, &errb, nil)
	}()
	select {
	case c := <-done:
		return result{c, out.String(), errb.String()}
	case <-time.After(10 * time.Second):
		t.Fatal("karya rewind hung")
		return result{}
	}
}

// answer replies to every query frame: sessions lists two ids, rewind answers
// with what the real server prints (see queryRewind).
func answerQueries(rewindOut string, rewindErr bool) func(*fakeserver.Server, *fakeserver.Session) {
	return func(srv *fakeserver.Server, s *fakeserver.Session) {
		for {
			f, err := srv.Recv(s)
			if err != nil {
				return
			}
			r := wire.Frame{Kind: wire.KindResult, ReplyTo: f.Seq, Query: f.Query}
			switch f.Query {
			case "sessions":
				r.Output = "newest (current)\nolder"
			case "rewind":
				r.Output, r.IsError = rewindOut, rewindErr
			}
			s.Emit(r)
		}
	}
}

const rewound = "rewound 2 prompt(s): 5 messages removed, 3 left. Files that tools changed are not restored.\n\nprompt: fix the bug"

func TestRewindResumeSendsQueryAndPrints(t *testing.T) {
	dir, srv := setup(t, answerQueries(rewound, false))
	r := runRW(t, dir, "--resume", "abc", "2")
	if r.code != 0 {
		t.Fatalf("code %d stderr %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "rewound 2 prompt(s)") || !strings.Contains(r.stdout, "prompt: fix the bug") {
		t.Fatalf("stdout %q", r.stdout)
	}
	var q *wire.Frame
	for _, f := range srv.Frames() {
		if f.Kind == wire.KindQuery && f.Query == "rewind" {
			f := f
			q = &f
		}
	}
	if q == nil || q.Session != "abc" || strings.TrimSpace(q.Text) != "2" {
		t.Fatalf("rewind query %+v", q)
	}
}

func TestRewindDefaultsToOnePromptOnTheLatestSession(t *testing.T) {
	dir, srv := setup(t, answerQueries(rewound, false))
	if r := runRW(t, dir); r.code != 0 {
		t.Fatalf("code %d stderr %s", r.code, r.stderr)
	}
	var q *wire.Frame
	for _, f := range srv.Frames() {
		if f.Kind == wire.KindQuery && f.Query == "rewind" {
			f := f
			q = &f
		}
	}
	if q == nil || q.Session != "newest" || strings.TrimSpace(q.Text) != "1" {
		t.Fatalf("rewind query %+v, want session newest, n 1", q)
	}
}

func TestRewindErrorExitsNonZeroAndSaysWhy(t *testing.T) {
	dir, _ := setup(t, answerQueries("rewind: a turn is running; cancel it first (esc)", true))
	r := runRW(t, dir, "--resume", "abc")
	if r.code != exitErr || !strings.Contains(r.stderr, "a turn is running") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if strings.TrimSpace(r.stdout) != "" {
		t.Fatalf("stdout should be empty on failure: %q", r.stdout)
	}
}

func TestRewindJSON(t *testing.T) {
	dir, _ := setup(t, answerQueries(rewound, false))
	r := runRW(t, dir, "--resume", "abc", "--json", "2")
	var o struct {
		Session string `json:"session"`
		OK      bool   `json:"ok"`
		Prompt  string `json:"prompt"`
		Output  string `json:"output"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &o); err != nil {
		t.Fatalf("not json: %q (%v)", r.stdout, err)
	}
	if !o.OK || o.Session != "abc" || o.Prompt != "fix the bug" || !strings.Contains(o.Output, "5 messages removed") {
		t.Fatalf("%+v", o)
	}
}

func TestRewindBadArgsAreUsageErrors(t *testing.T) {
	dir, _ := setup(t, answerQueries(rewound, false))
	for _, args := range [][]string{{"0"}, {"-1x"}, {"abc"}, {"1", "2"}, {"--continue", "--resume", "a"}, {"--bogus"}} {
		if r := runRW(t, dir, args...); r.code != exitUsage {
			t.Errorf("%v: code %d, want %d (stderr %q)", args, r.code, exitUsage, r.stderr)
		}
	}
}
