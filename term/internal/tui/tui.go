// Package tui is the terminal: it attaches to (or starts) the server for the
// current folder. -fake runs it against the built-in fake stream instead.
package tui

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/muthuishere/karya/core/worktree"
	"github.com/muthuishere/karya/term/internal/fake"
	"github.com/muthuishere/karya/term/internal/herdr"
	"github.com/muthuishere/karya/term/internal/link"
	"github.com/muthuishere/karya/term/internal/ui"
	"github.com/muthuishere/karya/term/internal/wire"
)

// ResumeArgv is what Herdr runs to reopen a session (the session id is appended).
var ResumeArgv = []string{"karya-term", "--resume"}

// Main runs the terminal UI and returns the exit code.
func Main(args []string) int { return run("", args) }

func run(sub string, args []string) int {
	args, wf := splitWorktreeFlags(args)
	fl := flag.NewFlagSet("karya", flag.ContinueOnError)
	useFake := fl.Bool("fake", false, "run against the fake stream, no server")
	rate := fl.Int("rate", 30, "fake text deltas per second (with -fake)")
	cont := fl.Bool("continue", false, "continue the newest session")
	fl.BoolVar(cont, "c", false, "short for --continue") // the usage (and karya -p) promise -c
	resume := fl.String("resume", "", "resume a session id")
	resumeGlobal := fl.Bool("resume-global", false, "open the picker of this folder's sessions across Karya and other agents")
	fl.BoolVar(resumeGlobal, "resume-all", false, "short for --resume-global")
	bypass := fl.Bool("bypass", false, "never ask before running tools (default mode asks before anything not read-only)")
	model := fl.String("model", os.Getenv("KARYA_MODEL"), "model to use, as provider/model (default: the folder's model)")
	var name string
	fl.StringVar(&name, "name", "", "name this session (unique among live sessions on this machine)")
	fl.StringVar(&name, "n", "", "short for --name")
	var files multiFlag
	fl.Var(&files, "file", "stage a stored file into this folder at startup: file_id:relative_path (repeatable, at most 20)")
	words, err := parseInterleaved(fl, args)
	if err != nil {
		return 2
	}
	cmdArg := sub // set when main.go took the command word off args
	if sub == "" {
		sub, words = commandWord(words)
	}
	prompt, id, err := subcommandWords(sub, words)
	if err != nil {
		fmt.Fprintln(os.Stderr, "karya:", err)
		return 2
	}
	switch sub {
	case "continue":
		*cont = true
	case "resume":
		if id != "" {
			*resume = id
		} else if *resume == "" {
			*resumeGlobal = true // no id: pick one
		}
	}
	if err := checkTmux(wf); err != nil {
		fmt.Fprintln(os.Stderr, "karya:", err)
		return 2
	}
	wd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	hint := firstStartHint(home, wd, *model, os.Getenv) // before anything creates ~/.karya
	ux := ui.LoadUX(name)
	if len(files) > 0 {
		notes, err := stageFiles(context.Background(), wd, files)
		if err != nil {
			fmt.Fprintln(os.Stderr, "karya:", err)
			return 2
		}
		ux.Notes = notes
	}
	if hint != "" {
		ux.Notes = append(ux.Notes, hint)
	}
	var p *tea.Program
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wt *worktree.Worktree
	inWtTmux := os.Getenv(adoptEnv) != "" && os.Getenv("TMUX") != "" // started by --tmux
	if !*useFake {
		var err error
		if wt, err = setupWorktree(ctx, wf, wd, *resume); err != nil {
			fmt.Fprintln(os.Stderr, "karya:", err)
			return 1
		}
	}
	if wt != nil {
		orig := wd
		wd = wt.Path
		if wf.tmux {
			if cmdArg != "" {
				args = append([]string{cmdArg}, args...)
			}
			return launchTmux(wt, args)
		}
		// Registered before the link's Close, so it runs after it.
		defer func() {
			removed := finishWorktree(context.Background(), wt, orig, os.Stdin, os.Stderr, isTerminal(os.Stdin))
			if removed && inWtTmux {
				killTmuxSession(tmuxSessionName(wt.Path)) // its dev-server panes have nothing left to serve
			}
		}()
	}

	var send func(wire.Out)
	resumed := false // a session was attached: its history comes before prompt
	if *useFake {
		send = fakeSender(ctx, *rate, func() *tea.Program { return p })
	} else {
		l, err := link.Dial(ctx, link.Options{Dir: wd, Continue: *cont, Resume: *resume, Bypass: *bypass})
		if err != nil {
			fmt.Fprintln(os.Stderr, "karya:", err)
			return 1
		}
		defer l.Close()
		resumed = l.Resumed() != ""
		var dead atomic.Bool // the link is gone for good: sends cannot succeed
		send = newSender(l.Send, func(in wire.In) { go p.Send(ui.InMsg{In: in}) }, dead.Load)
		go func() {
			b := NewBatcher(func(ins []wire.In) { p.Send(ui.InBatch(ins)) })
			err := l.Run(b.Add)
			b.Flush()
			dead.Store(true)
			p.Send(ui.InMsg{In: wire.Done{Reason: fmt.Sprint("disconnected: ", err, " (quit and start karya again)")}})
		}()
	}

	hr := herdr.New("karya", ResumeArgv) // nil outside a Herdr pane
	defer hr.Release()
	ui.Version = buildVersion()
	ui.LoadTheme()
	onState := hr.State
	if wt != nil {
		bound := ""
		onState = func(state, session, message string) {
			if session != "" && session != bound {
				bound = session
				_ = worktree.Bind(wt.Path, session) // so --resume can find (or miss) it
			}
			hr.State(state, session, message)
		}
	}
	ids := make(chan [2]string, 1)
	switchModel := ""
	fl.Visit(func(f *flag.Flag) { // only a flag given on the command line switches; KARYA_MODEL is the server's default
		if f.Name == "model" {
			switchModel = *model
		}
	})
	m := ui.New(ui.Config{Model: *model, SwitchModel: switchModel, Folder: filepath.Base(wd), Dir: wd, Bypass: *bypass, Send: send, OnState: onState, OnIdentity: latest(ids), Worktree: uiWorktree(wt), UX: ux, ResumeGlobal: *resumeGlobal, Prompt: prompt, AwaitHistory: resumed})
	p = tea.NewProgram(m)
	stopCtl := startCtl(canonDir(wd), p, ids)
	_, err = p.Run()
	stopCtl()
	m.ReleaseName()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// newSender turns link sends into the UI's send func. A failed submit or
// answer ends the turn with the reason. A failed background query (the
// footer's counts, a model list) is dropped: reporting it as a finished turn
// made the UI ask again, fail again and fill the screen with errors. Once
// the link is dead, a submit says so once and nothing else is attempted.
func newSender(send func(wire.Out) error, notify func(wire.In), dead func() bool) func(wire.Out) {
	return func(o wire.Out) {
		_, isQuery := o.(wire.Query)
		if dead() {
			if !isQuery {
				notify(wire.Done{Reason: "error: disconnected from the server; quit and start karya again"})
			}
			return
		}
		if err := send(o); err != nil && !isQuery {
			notify(wire.Done{Reason: "error: " + err.Error()})
		}
	}
}

func fakeSender(ctx context.Context, rate int, prog func() *tea.Program) func(wire.Out) {
	var streamCancel context.CancelFunc = func() {}
	return func(o wire.Out) {
		p := prog()
		switch o.(type) {
		case wire.Submit:
			streamCancel()
			var c context.Context
			c, streamCancel = context.WithCancel(ctx)
			go fake.Run(c, fake.Options{DeltasPerSec: rate, Duration: 15 * time.Second}, func(in wire.In) { p.Send(ui.InMsg{In: in}) })
		case wire.Cancel:
			streamCancel()
			go p.Send(ui.InMsg{In: wire.Done{Reason: "cancelled"}})
		}
	}
}

// Batcher coalesces server messages: consecutive text deltas merge, and the
// batch goes to the UI at most once per frame (33 ms), so a fast stream
// costs one update and one render per frame instead of one per delta.
type Batcher struct {
	mu    sync.Mutex
	buf   []wire.In
	armed bool
	send  func([]wire.In)
}

func NewBatcher(send func([]wire.In)) *Batcher { return &Batcher{send: send} }

const frame = 33 * time.Millisecond

func (b *Batcher) Add(in wire.In) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := in.(wire.Text); ok && len(b.buf) > 0 {
		if last, ok := b.buf[len(b.buf)-1].(wire.Text); ok && last.Session == t.Session {
			last.Delta += t.Delta
			b.buf[len(b.buf)-1] = last
			goto arm
		}
	}
	b.buf = append(b.buf, in)
arm:
	if !b.armed {
		b.armed = true
		time.AfterFunc(frame, b.Flush)
	}
}

func (b *Batcher) Flush() {
	b.mu.Lock()
	ins := b.buf
	b.buf, b.armed = nil, false
	b.mu.Unlock()
	if len(ins) > 0 {
		b.send(ins)
	}
}

// Version is set at release time (-ldflags -X); empty in a source build.
var Version string

// BuildVersion is the release version, the module version, or the git
// commit it was built from.
func BuildVersion() string { return buildVersion() }

// buildVersion is the release version, the module version, or the git commit
// it was built from.
func buildVersion() string {
	if Version != "" {
		return Version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	rev, dirty := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if rev == "" {
		return "dev"
	}
	if dirty {
		rev += "+"
	}
	return "dev " + rev
}
