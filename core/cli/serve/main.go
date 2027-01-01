// karyad is the per-folder background server.
//
//	karyad [--dir <path>] [--backend <url>] [--log <file>]
//
// It binds 127.0.0.1:0 and registers the address and an attach token in the
// user-only port file (core/portfile) before loading anything, so clients can
// connect at once. Config (rules, skills, backend overlay) becomes ready right
// after; turns submitted earlier wait for it. MCP servers connect in the
// background and their tools join the toolkit as each one arrives; no turn
// waits on them.
//
// Provider: the backend overlay wins; otherwise KARYA_BASE_URL, KARYA_MODEL,
// KARYA_STYLE (openai|anthropic, default openai). Compaction triggers at
// KARYA_CONTEXT_WINDOW × KARYA_COMPACT_FRACTION tokens (defaults 128000 × 0.8,
// provisional until S8; KARYA_COMPACT=off disables it). For a provider host
// other than OpenAI, Anthropic or OpenRouter, KARYA_API_KEY_ENV names the
// variable that holds its key; or KARYA_API_KEY=sec:NAME reads it from the
// user's sec vault (env:NAME also accepted). Never put a key value there. API keys stay in the
// environment (OPENAI_API_KEY / ANTHROPIC_API_KEY / OPENROUTER_API_KEY) and are
// read by Toolnexus.
package serve

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/transcript"
	"github.com/muthuishere/karya/core/wire"
)

// Main runs the per-folder server. Clients start it on demand; users never
// need to run it by hand.
func Main(args []string) int {
	if err := run(args); err != nil {
		log.Printf("karya serve: %v", err)
		return 1
	}
	return 0
}

func run(args []string) error {
	fl := flag.NewFlagSet("karya serve", flag.ContinueOnError)
	dir := fl.String("dir", ".", "working directory to serve")
	backendURL := fl.String("backend", os.Getenv("KARYA_BACKEND_URL"), "backend config URL (optional)")
	logPath := fl.String("log", "", "append logs to this file instead of stderr")
	idle := fl.Duration("idle", idleDefault(), "exit after this long with no client and no running turn (0 = never; env KARYA_IDLE)")
	harnessMode := fl.String("harness", os.Getenv("KARYA_HARNESS"), "default ToolNexus harness: standard, freehand, or codemode (env KARYA_HARNESS)")
	fl.String("harness-runtime", "", "no effect: codemode runs in-process (kept so old scripts still start)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if _, err := server.ParseHarness(*harnessMode); err != nil {
		return err
	}

	if *logPath != "" {
		_ = os.MkdirAll(filepath.Dir(*logPath), 0o700)
		// Rotate once if the log grew past 5 MiB so it never fills disk.
		if st, err := os.Stat(*logPath); err == nil && st.Size() > 5<<20 {
			_ = os.Rename(*logPath, *logPath+".1")
		}
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		log.SetOutput(f)
	}
	log.Printf("karyad: karya %s (wire protocol %d), pid %d", cmp.Or(server.Version, "unknown"), wire.Version, os.Getpid())
	paths, err := loader.DefaultPaths(*dir)
	if err != nil {
		return err
	}
	root := paths.Root

	sessDir := filepath.Join(root, ".karya", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		return fmt.Errorf("transcripts: %w", err)
	}
	if err := ignoreState(root); err != nil {
		log.Printf("karyad: .karya/.gitignore: %v", err) // not worth failing the start
	}
	store, err := transcript.Open(sessDir, transcript.Options{Lock: true})
	if errors.Is(err, transcript.ErrLocked) {
		return fmt.Errorf("another karyad already serves %s", root)
	}
	if err != nil {
		return fmt.Errorf("transcripts: %w", err)
	}
	defer store.Close()

	token := portfile.NewToken()
	srv := server.New(token, server.TranscriptSessions(store))
	srv.Root = root
	ln, err := server.Listen()
	if err != nil {
		return err
	}
	pid := os.Getpid()
	exe, _ := os.Executable()
	var built time.Time
	if st, err := os.Stat(exe); err == nil {
		built = st.ModTime()
	}
	if _, err := portfile.Write(portfile.Info{V: wire.Version, PID: pid, Addr: ln.Addr().String(), Dir: root, Token: token, Started: time.Now(), Exe: exe, Built: built}); err != nil {
		ln.Close()
		return fmt.Errorf("port file: %w", err)
	}
	defer portfile.Remove(root, pid)
	log.Printf("karyad: serving %s on %s", root, ln.Addr())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var engine atomic.Pointer[server.Toolnexus]
	go func() {
		e, err := configure(ctx, paths, root, *backendURL, store)
		if err != nil {
			log.Printf("karyad: config: %v", err)
			srv.SetEngine(nil, err)
			return
		}
		if err := e.SetDefaultHarness(*harnessMode); err != nil {
			log.Printf("karyad: harness: %v", err)
			srv.SetEngine(nil, err)
			return
		}
		engine.Store(e)
		srv.SetEngine(e, nil)
		go srv.DreamWhenIdle(ctx, e) // no-op unless ~/.karya/memory.json says dream: idle
	}()

	if n := srv.LoadWatches(); n > 0 {
		log.Printf("karyad: restarted %d saved watches", n)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	var idleTick <-chan time.Time
	if *idle > 0 {
		t := time.NewTicker(min(*idle/4, 30*time.Second))
		defer t.Stop()
		idleTick = t.C
	}
wait:
	select {
	case <-idleTick:
		if srv.IdleFor() < *idle {
			goto wait
		}
		log.Printf("karyad: idle for %v, exiting", *idle)
	case <-ctx.Done():
	case err := <-serveErr:
		if err != nil {
			log.Printf("karyad: serve: %v", err)
		}
	}
	srv.Shutdown(5 * time.Second)
	if e := engine.Load(); e != nil {
		e.Close()
	}
	return nil
}

// idleDefault is $KARYA_IDLE when it parses, else 30 minutes.
func idleDefault() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("KARYA_IDLE")); err == nil {
		return d
	}
	return 30 * time.Minute
}

// configure loads rules, skills and MCP config, applies the backend overlay
// and builds the engine. A configured backend that cannot be fetched is an
// error: turns report it instead of running without it.
func configure(ctx context.Context, paths loader.Paths, root, backendURL string, store tn.ConversationStore) (*server.Toolnexus, error) {
	var backend *loader.Backend
	if backendURL != "" {
		b, err := loader.FetchBackend(ctx, backendURL, 10*time.Second)
		if err != nil {
			return nil, err
		}
		backend = b
	}
	start := time.Now()
	cfg := loader.Load(paths, backend)
	for _, is := range cfg.MCP.Issues {
		log.Printf("karyad: mcp config skipped: %s", is)
	}

	// Provider config (~/.karya/karya.json, <folder>/.karya/karya.json):
	// used when a config file exists or KARYA_MODEL names "provider/model";
	// otherwise the legacy KARYA_BASE_URL/KARYA_MODEL env path below.
	reg, err := providers.Load(paths.Home, root)
	if err != nil {
		return nil, err
	}
	reg.HasSecret = keys.Has
	keys.SetAliases(reg.Secrets)
	for _, sk := range reg.Skipped {
		log.Printf("karyad: config skipped: %s", sk)
	}
	if backend == nil && os.Getenv("KARYA_BASE_URL") == "" {
		def := os.Getenv("KARYA_MODEL")
		if def == "" {
			def = reg.Model
		}
		if def == "" {
			def = reg.AutoModel() // the first agent or provider ready on this machine
		}
		if def == "" {
			return nil, errors.New("no provider ready on this machine (no claude, codex, grok or opencode CLI, no API key): create ~/.karya/karya.json with {\"model\":\"anthropic\"} (or any provider/model), or set KARYA_BASE_URL and KARYA_MODEL")
		}
		pd := server.Provider{}
		pd.ContextWindow, _ = strconv.Atoi(os.Getenv("KARYA_CONTEXT_WINDOW"))
		pd.CompactFraction, _ = strconv.ParseFloat(os.Getenv("KARYA_COMPACT_FRACTION"), 64)
		if os.Getenv("KARYA_COMPACT") == "off" {
			pd.CompactFraction = -1
		}
		e, err := server.NewToolnexus(ctx, root, pd, cfg, store)
		if err != nil {
			return nil, err
		}
		if err := e.UseRegistry(reg, def); err != nil {
			e.Close()
			return nil, err
		}
		log.Printf("karyad: config ready in %v: model %s, %d providers, %d rules files, %d skill dirs, %d mcp servers", time.Since(start).Round(time.Microsecond), def, len(reg.IDs()), len(cfg.Rules), len(cfg.SkillDirs), len(cfg.MCP.Servers))
		e.StartMCP(ctx, cfg.MCP.Servers, nil)
		return e, nil
	}

	p := server.Provider{BaseURL: os.Getenv("KARYA_BASE_URL"), Model: os.Getenv("KARYA_MODEL"), Style: tn.ClientStyle(os.Getenv("KARYA_STYLE"))}
	p.KeyEnv = os.Getenv("KARYA_API_KEY_ENV") // the variable's NAME; required for hosts other than OpenAI/Anthropic/OpenRouter
	// KARYA_API_KEY is a reference, never a value: sec:NAME (vault) or env:NAME.
	if ref := os.Getenv("KARYA_API_KEY"); ref != "" {
		k, err := keys.Resolve(ref)
		if err != nil {
			return nil, fmt.Errorf("KARYA_API_KEY %s: %w", ref, err)
		}
		if k.Env != "" {
			p.KeyEnv = k.Env
		}
		p.KeyValue = k.Value
	}
	p.ContextWindow, _ = strconv.Atoi(os.Getenv("KARYA_CONTEXT_WINDOW"))
	p.CompactFraction, _ = strconv.ParseFloat(os.Getenv("KARYA_COMPACT_FRACTION"), 64)
	if os.Getenv("KARYA_COMPACT") == "off" {
		p.CompactFraction = -1
	}
	if backend != nil {
		if backend.ContextWindow > 0 {
			p.ContextWindow = backend.ContextWindow
		}
		if backend.CompactFraction != 0 {
			p.CompactFraction = backend.CompactFraction
		}
		if backend.BaseURL != "" {
			p.BaseURL = backend.BaseURL
		}
		if backend.Model != "" {
			p.Model = backend.Model
		}
		if backend.Style != "" {
			p.Style = tn.ClientStyle(backend.Style)
		}
	}
	if p.Style == "" {
		p.Style = tn.StyleOpenAI
	}
	if p.BaseURL == "" || p.Model == "" {
		return nil, errors.New("no provider: set KARYA_BASE_URL and KARYA_MODEL, or a backend URL")
	}

	e, err := server.NewToolnexus(ctx, root, p, cfg, store)
	if err != nil {
		return nil, err
	}
	log.Printf("karyad: config ready in %v: %d rules files, %d skill dirs, %d mcp servers", time.Since(start).Round(time.Microsecond), len(cfg.Rules), len(cfg.SkillDirs), len(cfg.MCP.Servers))
	e.StartMCP(ctx, cfg.MCP.Servers, nil)
	return e, nil
}
