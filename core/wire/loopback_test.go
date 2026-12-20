package wire

import (
	"net"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestLoopbackBench is the S2 bar re-measured through this package's
// Encoder/Decoder (echo server, full encode+decode both ends).
// Run with KARYA_BENCH=1 go test -run LoopbackBench -v ./wire
func TestLoopbackBench(t *testing.T) {
	if os.Getenv("KARYA_BENCH") == "" {
		t.Skip("set KARYA_BENCH=1")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		d, e := NewDecoder(c), NewEncoder(c)
		for {
			f, err := d.Decode()
			if err != nil {
				return
			}
			if e.Encode(f) != nil {
				return
			}
		}
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	d, e := NewDecoder(c), NewEncoder(c)
	trip := func(size, n int) []time.Duration {
		f := Frame{Kind: KindToolResult, Session: "s", Turn: 1, ID: "c1", Output: strings.Repeat("x", size)}
		out := make([]time.Duration, n)
		for i := range out {
			f.Seq = uint64(i + 1)
			st := time.Now()
			if err := e.Encode(f); err != nil {
				t.Fatal(err)
			}
			g, err := d.Decode()
			if err != nil || len(g.Output) != size {
				t.Fatal(err)
			}
			out[i] = time.Since(st)
		}
		sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
		return out
	}
	trip(100, 500)
	pct := func(d []time.Duration, p float64) time.Duration { return d[int(float64(len(d)-1)*p)] }
	for _, tc := range []struct {
		size, n int
		bar     time.Duration
	}{{4000, 10000, time.Millisecond}, {1 << 20, 100, 15 * time.Millisecond}} {
		d := trip(tc.size, tc.n)
		t.Logf("| %d B | %d | %v | %v | %v | %v |", tc.size, tc.n, pct(d, .5), pct(d, .99), tc.bar, pct(d, .99) < tc.bar)
	}
}
