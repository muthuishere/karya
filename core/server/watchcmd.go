package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const cmdMaxLines = 50 // per fire; more are counted, not shown

// runCommand runs a long-lived command (a log tail, a test watcher, a
// stream) and fires with the output lines that match the filter, batched
// over cmdDebounce. When the command exits the watch fires once more with
// the exit status and stops.
func (s *Server) runCommand(ctx context.Context, w *watch) {
	var re *regexp.Regexp
	if w.Filter != "" {
		re, _ = regexp.Compile(w.Filter)
	}
	cmd := shellCommand(w.Target)
	cmd.Dir = s.Root
	setProcGroup(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		s.fire(ctx, w, fmt.Sprintf("[watch %s] command could not start: %v\n\nTask: %s", w.ID, err, w.Prompt))
		s.RemoveWatch("", w.ID)
		return
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		s.fire(ctx, w, fmt.Sprintf("[watch %s] command could not start: %v\n\nTask: %s", w.ID, err, w.Prompt))
		s.RemoveWatch("", w.ID)
		return
	}
	go func() { <-ctx.Done(); killProcGroup(cmd) }()

	lines := make(chan string, 256)
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if l := sc.Text(); re == nil || re.MatchString(l) {
				lines <- l
			}
		}
		close(lines)
	}()
	var batch []string
	extra := 0
	var flush <-chan time.Time
	send := func() {
		if len(batch) == 0 {
			return
		}
		more := ""
		if extra > 0 {
			more = fmt.Sprintf("\n(+%d more lines)", extra)
		}
		s.fire(ctx, w, fmt.Sprintf("[watch %s] `%s` printed:\n%s%s\n\nTask: %s", w.ID, w.Target, strings.Join(batch, "\n"), more, w.Prompt))
		batch, extra, flush = nil, 0, nil
	}
	for {
		select {
		case <-ctx.Done():
			return
		case l, ok := <-lines:
			if !ok {
				send()
				err := cmd.Wait()
				if ctx.Err() == nil {
					s.fire(ctx, w, fmt.Sprintf("[watch %s] `%s` exited (%v); the watch stopped.\n\nTask: %s", w.ID, w.Target, exitText(err), w.Prompt))
					s.RemoveWatch("", w.ID)
				}
				return
			}
			if len(batch) < cmdMaxLines {
				batch = append(batch, l)
			} else {
				extra++
			}
			if flush == nil {
				flush = time.After(cmdDebounce)
			}
		case <-flush:
			send()
		}
	}
}

func exitText(err error) string {
	if err == nil {
		return "exit 0"
	}
	return err.Error()
}

func shellCommand(c string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/C", c)
	}
	return exec.Command("sh", "-c", c)
}

// ---- persistence: watches survive a server restart ----

type savedWatch struct {
	ID, Session, Mode string
	Spec              WatchSpec
}

func (s *Server) watchFile() string {
	if s.Root == "" {
		return ""
	}
	return filepath.Join(s.Root, ".karya", "watches.json")
}

func (s *Server) saveWatches() {
	p := s.watchFile()
	if p == "" {
		return
	}
	s.w.mu.Lock()
	var all []savedWatch
	for _, w := range s.w.m {
		all = append(all, savedWatch{ID: w.ID, Session: w.Session, Mode: w.mode, Spec: WatchSpec{Kind: w.Kind, Target: w.Target, Every: w.Every, Prompt: w.Prompt, Filter: w.Filter, SendTo: w.SendTo}})
	}
	s.w.mu.Unlock()
	b, _ := json.MarshalIndent(all, "", "  ")
	os.MkdirAll(filepath.Dir(p), 0o700)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, p)
		if err == nil {
			return
		}
	}
	log.Printf("karyad: could not save watches to %s", p)
}

// LoadWatches restarts the watches saved for this folder. Each takes a
// fresh baseline; a change made while the server was down is not replayed.
func (s *Server) LoadWatches() int {
	p := s.watchFile()
	if p == "" {
		return 0
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	var all []savedWatch
	if json.Unmarshal(b, &all) != nil {
		log.Printf("karyad: ignoring unreadable %s", p)
		return 0
	}
	n := 0
	for _, sw := range all {
		var k int
		fmt.Sscanf(sw.ID, "w%d", &k)
		s.w.mu.Lock()
		if k > s.w.next {
			s.w.next = k
		}
		s.w.mu.Unlock()
		if _, err := s.startWatch(sw.ID, sw.Session, sw.Mode, sw.Spec); err == nil {
			n++
		}
	}
	return n
}
