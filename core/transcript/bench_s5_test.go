package transcript

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestS5 times Save as the Toolnexus loop calls it: the full message list each
// finished turn, growing to 200 KB. Run: S5=1 go test -run TestS5 -v ./transcript
func TestS5(t *testing.T) {
	if os.Getenv("S5") == "" {
		t.Skip("set S5=1")
	}
	for _, mode := range []SyncMode{SyncBackground, SyncEvery, SyncNone} {
		for _, turnKB := range []int{2, 10} {
			s, _ := Open(t.TempDir(), Options{Sync: mode})
			turn := m("assistant", strings.Repeat("y", turnKB*1024))
			var d []time.Duration
			for sess := 0; len(d) < 1000; sess++ {
				var msgs []any
				for len(msgs)*turnKB < 200 && len(d) < 1000 {
					msgs = append(msgs, turn, m("user", fmt.Sprint(len(d))))
					t0 := time.Now()
					if err := s.Save(fmt.Sprint(sess), msgs); err != nil {
						t.Fatal(err)
					}
					d = append(d, time.Since(t0))
					time.Sleep(2 * time.Millisecond)
				}
			}
			s.Close()
			sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
			fmt.Printf("| %s | %d KB turn | p50 %v | p99 %v | %v |\n", mode, turnKB, d[500], d[990], d[990] < 5*time.Millisecond)
		}
	}
}
