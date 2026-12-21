package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/memory"
	"github.com/muthuishere/karya/core/providers"
)

// The dream pass consolidates one memory store: one model call proposes the
// reorganized store as JSON (memory.Plan), and memory.ApplyPlan validates
// and applies it. Old versions and dropped files go to archive/, nothing is
// deleted. It costs a model call, so it runs only when asked (/dream) unless
// the machine settings say dream: idle.

// dreaming counts passes in flight; the server is not idle while one runs
// (so idle shutdown cannot cut a pass short).
var dreaming atomic.Int32

const dreamPrompt = `You tidy an AI coding agent's long-term memory store. You get every memory file in the store (title, hook, type, body) and the current index.
Return the reorganized store as one JSON object and nothing else:
{"memories":[{"file":"name.md","title":"...","hook":"...","type":"preference|fact|decision|pointer","body":"..."}],"archive":["stale.md"],"notes":"one line on what changed"}
Rules:
- Merge files that cover the same topic into one; drop exact or near duplicates.
- Where two memories disagree, keep the newer one (updatedAt) and drop the older claim.
- Archive memories that are clearly obsolete or are only a record of one past session.
- Keep every fact that is still useful. Do not invent anything; reword only to merge or shorten.
- Each file: a short kebab-case name ending in .md, title under 100 characters, hook one line under 150 characters saying when it matters, body under 3500 bytes.
- List memories in the order the index should show them, most broadly useful first.
- Never include secret values (keys, tokens, passwords); keep references like sec:NAME as they are.
- To keep a file's body exactly as it is, list it with "body":"" (title and hook may still change); write a body only for files you merge or rewrite.
- A file you neither list in memories nor in archive is archived.`

// dreamProvider is the model the pass runs on: the settings' dreamModel,
// else the folder's default model. It must be an HTTP API model.
func (e *Toolnexus) dreamProvider(s memory.Settings) (Provider, error) {
	var p Provider
	var err error
	if s.DreamModel != "" {
		reg := e.Registry()
		if reg == nil {
			return Provider{}, fmt.Errorf("dreamModel %s needs a provider config (~/.karya/karya.json)", s.DreamModel)
		}
		p, err = e.fromRef(reg, s.DreamModel)
	} else {
		p, err = e.ProviderFor("")
	}
	if err != nil {
		return Provider{}, err
	}
	if p.kind() != providers.KindHTTP {
		return Provider{}, fmt.Errorf("the dream pass needs an API model; %s is an agent (set dreamModel in ~/.karya/memory.json)", p.label())
	}
	return p, nil
}

// Dream consolidates the named store ("" = project).
func (e *Toolnexus) Dream(ctx context.Context, storeName string) (string, error) {
	s := e.memorySettings()
	if !s.On() {
		return "", errors.New("auto-memory is off")
	}
	if s.DreamMode() == memory.DreamOff {
		return "", errors.New("the dream pass is off in the memory settings (dream: off)")
	}
	st, err := memory.Find(e.memoryStores(s), storeName)
	if err != nil {
		return "", err
	}
	if st.ReadOnly {
		return "", fmt.Errorf("the %s memory store is read-only", st.Name)
	}
	ens, err := st.Entries()
	if err != nil {
		return "", err
	}
	if len(ens) < 2 {
		return fmt.Sprintf("%s memory has %d file(s): nothing to consolidate", st.Name, len(ens)), nil
	}
	p, err := e.dreamProvider(s)
	if err != nil {
		return "", err
	}
	dreaming.Add(1)
	defer dreaming.Add(-1)

	in, _ := json.MarshalIndent(map[string]any{"store": st.Name, "index": st.Index(), "memories": ens}, "", " ")
	c := tn.CreateClient(tn.ClientOptions{
		BaseURL: p.BaseURL, Style: p.Style, Model: p.Model,
		APIKeyEnv: p.KeyEnv, APIKey: p.apiKey(), Headers: p.Headers,
		SystemPrompt: dreamPrompt, MaxTurns: 1,
		HTTPClient: e.oneShot(dreamSession, roleDream, p), // metered, not marked, like a summary (cachetel.go)
	})
	res, err := c.Run(ctx, "The memory store:\n"+string(in), nil)
	if err != nil {
		return "", fmt.Errorf("dream: %w", err)
	}
	plan, err := memory.ParsePlan(res.Text)
	if err != nil {
		return "", err
	}
	out, err := st.ApplyPlan(plan, memory.Snapshot(ens), memorySecret(p, e.provider), time.Now())
	if err != nil {
		return "", err
	}
	e.noteMemoryAll(e.memoryOnNote(fmt.Sprintf("The %s memory store was just consolidated.", st.Name)))
	msg := fmt.Sprintf("dreamed %s memory with %s: %d files kept as they were, %d written, %d archived", st.Name, p.label(), out.Kept, out.Written, out.Archived)
	if out.ArchiveDir != "" {
		msg += "\nprevious versions: " + out.ArchiveDir
	}
	if strings.TrimSpace(plan.Notes) != "" {
		msg += "\n" + strings.TrimSpace(plan.Notes)
	}
	return msg, nil
}

// TurnIdleFor is how long no turn has run (0 while one runs or a dream
// pass is in flight). Clients may stay attached: an open, quiet terminal is
// idle for the dream trigger.
func (s *Server) TurnIdleFor() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running > 0 || dreaming.Load() > 0 {
		return 0
	}
	return time.Since(s.lastBusy)
}

// DreamWhenIdle runs the project store's dream pass when the machine
// settings say dream: idle, the server has had no turn for
// dreamIdleMinutes, and at least dreamMinWrites memory writes happened
// since the last pass. It checks once a minute until ctx ends. With the
// default settings (dream: manual) it never calls a model.
func (s *Server) DreamWhenIdle(ctx context.Context, e *Toolnexus) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if msg, ran := s.idleDream(ctx, e); ran {
				log.Printf("karyad: idle %s", msg)
			}
		}
	}
}

// dreamRetry is the least time between automatic attempts on one store.
const dreamRetry = 6 * time.Hour

// idleDream is one check of the idle trigger.
func (s *Server) idleDream(ctx context.Context, e *Toolnexus) (string, bool) {
	set := e.memorySettings()
	if !set.On() || set.DreamMode() != memory.DreamIdle || set.ReadOnly {
		return "", false
	}
	if s.TurnIdleFor() < time.Duration(set.IdleMinutes())*time.Minute {
		return "", false
	}
	st, err := memory.Find(e.memoryStores(set), memory.KindProject)
	if err != nil {
		return "", false
	}
	if ds := st.State(); ds.Writes < set.MinWrites() || time.Since(ds.LastTry) < dreamRetry {
		return "", false
	}
	st.MarkTried(time.Now())
	msg, err := e.Dream(ctx, st.Name)
	if err != nil {
		return "dream failed: " + logSafe(Provider{}, err).Error(), true
	}
	return msg, true
}
