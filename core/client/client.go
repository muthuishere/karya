// Package client finds, starts and talks to the per-folder server. Shared by
// karya-p and the terminal; stdlib + wire + portfile only.
package client

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

// ErrNoServer means no live server is registered and none could be spawned.
var ErrNoServer = errors.New("client: no server for this directory")

// Locate returns a live server for dir. A port file whose address refuses a
// connection is stale: it is removed (only if it still names the same pid)
// and ErrNoServer is returned. An insecure file is an error, never removed.
func Locate(ctx context.Context, dir string) (portfile.Info, net.Conn, error) {
	info, _, err := portfile.Read(dir)
	if errors.Is(err, portfile.ErrNotFound) {
		return info, nil, ErrNoServer
	}
	if err != nil {
		return info, nil, err
	}
	if info.V != wire.Version {
		return info, nil, fmt.Errorf("client: server speaks v%d, client v%d", info.V, wire.Version)
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "tcp", info.Addr)
	if err != nil {
		_ = portfile.Remove(dir, info.PID)
		return info, nil, fmt.Errorf("%w (stale port file removed: %v)", ErrNoServer, err)
	}
	if stale(info) {
		c.Close()
		stopServer(info.PID)
		_ = portfile.Remove(dir, info.PID)
		return info, nil, fmt.Errorf("%w (server was running an older build; restarted)", ErrNoServer)
	}
	return info, c, nil
}

// stale reports whether the server's binary has been rebuilt since it
// started (a newer karya on disk).
func stale(info portfile.Info) bool {
	if info.PID == os.Getpid() { // an in-process server (tests): never stop ourselves
		return false
	}
	if info.Exe == "" || info.Built.IsZero() {
		return true // written before servers recorded their build: older than any build that checks
	}
	st, err := os.Stat(info.Exe)
	return err == nil && st.ModTime().After(info.Built)
}

// stopServer asks pid to exit and waits up to 3 s for it.
func stopServer(pid int) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if p.Signal(os.Interrupt) != nil {
		return
	}
	for i := 0; i < 30; i++ {
		if p.Signal(syscall.Signal(0)) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	p.Kill()
}

// SpawnFunc starts a server for dir. It should return once the process is
// launched; Ensure polls the port file afterwards.
type SpawnFunc func(dir string) error

// ExecSpawn runs `karyad --dir <dir>` detached ($KARYAD overrides the binary
// path; otherwise karyad is looked up next to the current executable, then
// on PATH). Output goes to the null device; the server logs on its own.
// ServeCommand, when set, is the argv that starts a server (the single karya
// binary sets it to itself plus "serve"); --dir <dir> is appended.
var ServeCommand []string

func ExecSpawn(dir string) error {
	argv := ServeCommand
	bin := os.Getenv("KARYAD")
	if bin != "" {
		argv = nil
	}
	if len(argv) > 0 {
		bin = argv[0]
	}
	if bin == "" {
		if exe, err := os.Executable(); err == nil {
			cand := sibling(exe, "karyad")
			if _, err := os.Stat(cand); err == nil {
				bin = cand
			}
		}
	}
	if bin == "" {
		p, err := exec.LookPath("karyad")
		if err != nil {
			return fmt.Errorf("%w: karyad not found", ErrNoServer)
		}
		bin = p
	}
	// Absolute, so karyad started with cmd.Dir = dir does not serve dir/dir.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	dir = abs
	logFile := filepath.Join(dir, ".karya", "karyad.log")
	_ = os.MkdirAll(filepath.Dir(logFile), 0o700)
	cmd := exec.Command(bin, append(append([]string{}, argv[min(1, len(argv)):]...), "--dir", dir, "--log", logFile)...)
	cmd.Dir = dir
	Detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// StartWait is how long to wait for a server this process started. A start
// takes about 0.15 s, but on a busy Windows machine with a virus scanner some
// took more than 5 s.
var StartWait = func() time.Duration {
	if runtime.GOOS == "windows" {
		return 20 * time.Second
	}
	return 5 * time.Second
}()

// Ensure locates a server for dir, spawning one with spawn (nil = no spawn)
// and waiting up to timeout for its port file.
func Ensure(ctx context.Context, dir string, spawn SpawnFunc, timeout time.Duration) (*Conn, error) {
	info, c, err := Locate(ctx, dir)
	if err == nil {
		return NewConn(c, info.Token), nil
	}
	if !errors.Is(err, ErrNoServer) || spawn == nil {
		return nil, err
	}
	if err := spawn(dir); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		info, c, err = Locate(ctx, dir)
		if err == nil {
			return NewConn(c, info.Token), nil
		}
		if !errors.Is(err, ErrNoServer) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: spawned server not ready after %v", ErrNoServer, timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Conn is one client connection: a single writer, a single reader.
// Send is safe for concurrent use (Ctrl-C handler + main loop).
type Conn struct {
	c     net.Conn
	token string
	enc   *wire.Encoder
	dec   *wire.Decoder
	mu    sync.Mutex
	seq   uint64
	seen  wire.SeqTracker
}

// NewConn wraps an established connection. Its numbers start at a random place:
// every client of a session sees reply_to, and two that both counted from 1
// would take each other's turns for their own.
func NewConn(c net.Conn, token string) *Conn {
	return &Conn{c: c, token: token, enc: wire.NewEncoder(c), dec: wire.NewDecoder(c), seq: rand.Uint64N(1 << 51)}
}

// Send stamps v, token and the next client seq, then writes f. Returns the
// seq used (a rejected done echoes it as reply_to).
func (c *Conn) Send(f wire.Frame) (uint64, error) {
	c.mu.Lock()
	c.seq++
	f.Seq = c.seq
	// An attach from the start asks for events already seen to come again
	// (a switch back to a session): stop treating them as duplicates.
	if f.Kind == wire.KindAttach && f.Since == 0 && f.Session != "" {
		c.seen.Forget(f.Session)
	}
	f.V = wire.Version
	f.Token = c.token
	c.mu.Unlock()
	return f.Seq, c.enc.Encode(f)
}

// Recv returns the next server frame. Duplicate/out-of-order seqs (replays
// after reconnect) are dropped silently. Recoverable frame errors are
// returned so the caller can log them and keep reading.
func (c *Conn) Recv() (wire.Frame, error) {
	for {
		f, err := c.dec.Decode()
		if err != nil {
			return f, err
		}
		c.mu.Lock()
		fresh := c.seen.Accept(f)
		c.mu.Unlock()
		if !fresh {
			continue
		}
		return f, nil
	}
}

// Close detaches. It never cancels the turn; send KindCancel for that.
func (c *Conn) Close() error { return c.c.Close() }
