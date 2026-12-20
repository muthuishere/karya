// Package fake produces a synthetic server stream for building and
// benchmarking the terminal before the real server exists.
//
// The stream only uses ASCII so benchmarks can use non-ASCII runes as unique
// key-echo markers.
package fake

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/muthuishere/karya/term/internal/wire"
)

// Options controls the stream rate.
type Options struct {
	DeltasPerSec int           // text deltas per second
	ToolEvery    time.Duration // a tool_call (+ result 300ms later) every N
	Duration     time.Duration // 0 = forever
	Seed         int64
}

var words = strings.Fields(`the server streams tokens while the terminal keeps the composer
responsive and renders only the tail of the transcript using cached blocks for finished
paragraphs so input never waits for a redraw of history karya tool patch model usage`)

// Run emits messages to send until ctx is done or Duration elapses. It ends
// with a Done message.
func Run(ctx context.Context, o Options, send func(wire.In)) {
	if o.DeltasPerSec <= 0 {
		o.DeltasPerSec = 100
	}
	if o.ToolEvery <= 0 {
		o.ToolEvery = 2 * time.Second
	}
	r := rand.New(rand.NewSource(o.Seed))
	tick := time.NewTicker(time.Second / time.Duration(o.DeltasPerSec))
	defer tick.Stop()
	toolT := time.NewTicker(o.ToolEvery)
	defer toolT.Stop()
	usageT := time.NewTicker(time.Second)
	defer usageT.Stop()
	var end <-chan time.Time
	if o.Duration > 0 {
		end = time.After(o.Duration)
	}
	g := &gen{r: r}
	n, in, out := 0, 1200, 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-end:
			send(wire.Done{Reason: "end"})
			return
		case <-tick.C:
			send(wire.Text{Delta: g.next()})
			out++
		case <-usageT.C:
			send(wire.Usage{Model: "fake-model", Input: in, Output: out})
		case <-toolT.C:
			n++
			id := fmt.Sprintf("t%d", n)
			c := wire.ToolCall{ID: id, Name: "bash", Summary: fmt.Sprintf("go test ./pkg%d/...", n)}
			switch n % 4 {
			case 1:
				c.Name, c.Summary, c.Patch = "edit", fmt.Sprintf("internal/x%d.go", n), samplePatch(n)
			case 2:
				c.Name, c.Summary = "mcp__github__search", "repo:karya is:open"
			}
			send(c)
			ok := n%7 != 0
			time.AfterFunc(300*time.Millisecond, func() {
				send(wire.ToolResult{ID: id, OK: ok, Output: "exit status 1", Elapsed: 300})
			})
			if n%5 == 0 {
				send(wire.Todo{Items: []wire.TodoItem{
					{Text: "read code", Status: "done"},
					{Text: fmt.Sprintf("step %d", n), Status: "active"},
					{Text: "write tests", Status: "pending"},
				}})
			}
		}
	}
}

type gen struct {
	r     *rand.Rand
	queue []string
}

func (g *gen) next() string {
	if len(g.queue) == 0 {
		g.queue = strings.SplitAfter(g.paragraph(), " ")
	}
	d := g.queue[0]
	g.queue = g.queue[1:]
	return d
}

func (g *gen) sentence(n int) string {
	ws := make([]string, n)
	for i := range ws {
		ws[i] = words[g.r.Intn(len(words))]
	}
	return strings.Join(ws, " ")
}

func (g *gen) paragraph() string {
	switch g.r.Intn(6) {
	case 0:
		return "## " + g.sentence(4) + "\n\n"
	case 1:
		return "- " + g.sentence(6) + "\n- **" + g.sentence(3) + "** " + g.sentence(5) + "\n\n"
	case 2:
		return "```go\nfunc f() error {\n\treturn nil // " + g.sentence(3) + "\n}\n```\n\n"
	default:
		return g.sentence(20+g.r.Intn(30)) + " `code` " + g.sentence(10) + ".\n\n"
	}
}

func samplePatch(n int) string {
	return fmt.Sprintf("@@ -%d,4 +%d,5 @@\n func f() {\n-\treturn old\n+\treturn new\n+\t// added %d\n }\n", n, n, n)
}
