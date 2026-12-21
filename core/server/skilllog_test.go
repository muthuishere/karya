package server

import (
	"log"
	"sync"
	"testing"
	"time"
)

// The log's writer is put back when loads overlap and when one panics.
func TestSkillLoadsPutTheLogBack(t *testing.T) {
	logLines(t)
	want := log.Writer()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				withoutSkillLines(func() { log.Print("[toolnexus] duplicate skill name \"x\"") })
			}
		})
	}
	wg.Wait()
	if log.Writer() != want {
		t.Fatalf("after overlapping loads the log writes to %T", log.Writer())
	}
	func() {
		defer func() { _ = recover() }()
		withoutSkillLines(func() { panic("a bad skill") })
	}()
	if log.Writer() != want {
		t.Fatalf("after a panic the log writes to %T", log.Writer())
	}
	done := make(chan struct{})
	go func() { withoutSkillLines(func() {}); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a panic left the lock held")
	}
}
