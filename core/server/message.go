package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	kclient "github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/wire"
)

// Host is what a turn's host tools (watch_*, agents_list, message_send) act
// on: this server, bound to the turn's session and permission mode.
type Host struct {
	S       *Server
	Session string
	Mode    string
}

// AgentInfo is one running Karya server (a folder) on this machine.
type AgentInfo struct {
	Folder   string
	PID      int
	Alive    bool
	Self     bool
	Sessions []string // newest first, at most 3
}

// Agents lists Karya servers registered for this user.
func (h *Host) Agents(ctx context.Context) ([]AgentInfo, error) {
	infos, err := portfile.List()
	if err != nil {
		return nil, err
	}
	var out []AgentInfo
	for _, in := range infos {
		a := AgentInfo{Folder: in.Dir, PID: in.PID, Self: in.Dir == h.S.Root}
		d := net.Dialer{Timeout: 300 * time.Millisecond}
		if c, err := d.DialContext(ctx, "tcp", in.Addr); err == nil {
			a.Alive = true
			c.Close()
		}
		a.Sessions = recentSessions(in.Dir, 3)
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Folder < out[j].Folder })
	return out, nil
}

func recentSessions(dir string, n int) []string {
	ents, _ := filepath.Glob(filepath.Join(dir, ".karya", "sessions", "*.jsonl"))
	type st struct {
		id string
		t  time.Time
	}
	var all []st
	for _, p := range ents {
		if fi, err := os.Stat(p); err == nil {
			all = append(all, st{strings.TrimSuffix(filepath.Base(p), ".jsonl"), fi.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.After(all[j].t) })
	var out []string
	for i := 0; i < len(all) && i < n; i++ {
		out = append(out, all[i].id)
	}
	return out
}

// Send delivers text to another agent as a new prompt there:
//   - to = a folder (absolute path, or a unique folder name) of a running
//     Karya server; session picks a session there (empty = its newest);
//   - to = this folder with a session id: another session of this server;
//   - to = "herdr:<target>": any agent reachable through herdr-expose.
//
// The receiving turn runs in default permission mode: a message can never
// grant bypass to another folder.
func (h *Host) Send(ctx context.Context, to, session, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("empty message")
	}
	from := fmt.Sprintf("[message from the Karya agent in %s, session %s]\n%s\n\n(To reply: message_send to=%q session=%q.)", h.S.Root, h.Session, text, h.S.Root, h.Session)
	if t, ok := strings.CutPrefix(to, "herdr:"); ok {
		bin, err := exec.LookPath("herdr-expose")
		if err != nil {
			return "", errors.New("herdr-expose is not installed")
		}
		out, err := exec.CommandContext(ctx, bin, "msg", "send", t, from).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("herdr-expose: %v: %s", err, strings.TrimSpace(string(out)))
		}
		return "sent via herdr: " + strings.TrimSpace(string(out)), nil
	}
	dir, err := h.resolve(to)
	if err != nil {
		return "", err
	}
	if dir == h.S.Root {
		if session == "" || session == h.Session {
			return "", errors.New("to message this folder, name another session")
		}
		if !validID(session) {
			return "", errors.New("invalid session id")
		}
		no, err := h.S.Inject(session, from, ModeDefault)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("delivered to session %s here (turn %d)", session, no), nil
	}
	conn, err := kclient.Ensure(ctx, dir, nil, 0) // never spawns: only running agents
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	defer conn.Close() // detach; the turn there keeps running
	// No session named: continue its newest, or start one if it has none.
	cont := session == "" && len(recentSessions(dir, 1)) > 0
	seq, err := conn.Send(wire.Frame{Kind: wire.KindSubmit, Prompt: from, Session: session, Continue: cont, Mode: ModeDefault})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got := make(chan wire.Frame, 1)
	go func() {
		for {
			f, err := conn.Recv()
			if err != nil {
				close(got)
				return
			}
			if f.Session != "" && (f.ReplyTo == 0 || f.ReplyTo == seq) {
				got <- f
				return
			}
		}
	}()
	select {
	case f, ok := <-got:
		if !ok {
			return "", errors.New("connection closed before the message was accepted")
		}
		if f.Kind == wire.KindDone && f.Status == wire.StatusRejected {
			return "", fmt.Errorf("refused: %s", f.Error)
		}
		return fmt.Sprintf("delivered to %s session %s (turn %d)", dir, f.Session, f.Turn), nil
	case <-ctx.Done():
		return "", errors.New("no answer from " + dir)
	}
}

// resolve turns a folder path or a unique folder name into a registered dir.
func (h *Host) resolve(to string) (string, error) {
	if to == "" || to == "." {
		return h.S.Root, nil
	}
	infos, err := portfile.List()
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(to) {
		c, _ := portfile.Canonical(to)
		for _, in := range infos {
			if in.Dir == c || in.Dir == to {
				return in.Dir, nil
			}
		}
		if c == h.S.Root {
			return c, nil
		}
		return "", fmt.Errorf("no running Karya agent in %s", to)
	}
	var hits []string
	for _, in := range infos {
		if filepath.Base(in.Dir) == to {
			hits = append(hits, in.Dir)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("no running Karya agent in a folder named %q (agents_list shows them)", to)
	}
	return "", fmt.Errorf("%q is ambiguous: %s", to, strings.Join(hits, ", "))
}
