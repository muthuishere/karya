package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/diskaccess"
	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/loader"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/providers"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

// probeArg makes karya doctor print its own disk access and exit: it is what
// a server started from here would be told.
const probeArg = "--disk-probe"

func realDeps(h Host) deps {
	return deps{
		host: h, goos: runtime.GOOS, limit: 3 * time.Second,
		disk: diskaccess.Check, diskAsServer: diskAsServer, survives: diskaccess.SurvivesUpdate,
		server: askServer, lookPath: exec.LookPath,
		openSettings: func() error { return exec.Command("/usr/bin/open", diskaccess.SettingsURL).Run() },
	}
}

func checkVersion(d deps) Check {
	exe, _ := os.Executable()
	return Check{Name: "version", Status: OK, Detail: "karya " + d.host.Version + "  " + exe}
}

// ---- disk access --------------------------------------------------------

func checkDisk(d deps) Check {
	return diskCheck("disk_access", d.disk(), d)
}

// diskCheck words a result. The fix is always about the app macOS charges:
// a permission given to karya itself is not looked at when a terminal
// started it.
func diskCheck(name string, r diskaccess.Result, d deps) Check {
	c := Check{Name: name, App: r.App}
	app := r.App
	if app == "" {
		app = "the app that started karya (your terminal)"
	}
	switch r.Status {
	case diskaccess.Granted:
		c.Status, c.Detail = OK, "Full Disk Access is on, through "+app
	case diskaccess.NotApplicable:
		c.Status, c.Detail = Skip, "only macOS has Full Disk Access"
	case diskaccess.Denied:
		c.Status, c.Detail = Fail, "no Full Disk Access; macOS decides by "+app
		c.Fix = "turn on " + app + " in System Settings > Privacy & Security > Full Disk Access\n(karya doctor --open-settings opens it), then quit that app completely and start it again"
		if r.App != "" {
			if !strings.HasSuffix(r.App, ".app") {
				c.Fix += "\nif it is not in the list, add it with the + button"
			}
			if survives, known := d.survives(r.App); known && !survives {
				c.Fix += "\nit is ad-hoc signed, so the permission is lost each time that program is updated"
			}
		}
	default:
		c.Status, c.Detail = Warn, "could not tell: "+r.Detail
	}
	return c
}

// diskAsServer runs this binary detached, the way a client starts a server,
// and returns what it found.
func diskAsServer(dir string) (diskaccess.Result, error) {
	var r diskaccess.Result
	exe, err := os.Executable()
	if err != nil {
		return r, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "doctor", probeArg)
	cmd.Dir = dir
	client.Detach(cmd)
	out, err := cmd.Output()
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(out, &r)
}

// ---- the folder's server ------------------------------------------------

// serverState is what a look at the folder's server found.
type serverState struct {
	running bool
	pid     int
	older   bool // its binary has been replaced on disk since it started
	// noReport: it answered but does not know the doctor query.
	noReport bool
	report   server.DoctorReport
	err      error
}

// askServer looks without touching: client.Locate would stop a server whose
// binary was rebuilt and delete a stale port file.
func askServer(dir string) serverState {
	info, _, err := portfile.Read(dir)
	if errors.Is(err, portfile.ErrNotFound) {
		return serverState{}
	}
	if err != nil {
		return serverState{err: err}
	}
	nc, err := net.DialTimeout("tcp", info.Addr, time.Second)
	if err != nil {
		return serverState{} // a leftover port file; the next client clears it
	}
	defer nc.Close()
	s := serverState{running: true, pid: info.PID}
	// As client.Locate decides it: no recorded build is older than any that is.
	if info.Exe == "" || info.Built.IsZero() {
		s.older = true
	} else if st, err := os.Stat(info.Exe); err == nil {
		s.older = st.ModTime().After(info.Built)
	}
	if info.V != wire.Version {
		s.err = fmt.Errorf("it speaks protocol v%d, this karya v%d", info.V, wire.Version)
		return s
	}
	nc.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	c := client.NewConn(nc, info.Token)
	seq, err := c.Send(wire.Frame{Kind: wire.KindQuery, Query: "doctor"})
	if err != nil {
		s.err = err
		return s
	}
	for {
		f, err := c.Recv()
		if err != nil {
			s.err = fmt.Errorf("it did not answer: %w", err)
			return s
		}
		if f.Kind != wire.KindResult || f.ReplyTo != seq {
			continue
		}
		if f.IsError {
			s.noReport = true
			return s
		}
		if err := json.Unmarshal([]byte(f.Output), &s.report); err != nil {
			s.err = fmt.Errorf("its answer: %w", err)
		}
		return s
	}
}

func checkServer(dir string, d deps) []Check {
	s := d.server(dir)
	c := Check{Name: "server", Status: OK}
	disk := Check{Name: "server_disk_access"}
	if !s.running {
		c.Detail = "not running; the next karya in this folder starts it"
		if s.err != nil {
			c.Status, c.Detail = Fail, s.err.Error()
		}
		if d.goos != "darwin" {
			return []Check{c, diskCheck(disk.Name, diskaccess.Result{Status: diskaccess.NotApplicable}, d)}
		}
		r, err := d.diskAsServer(dir)
		if err != nil {
			r = diskaccess.Result{Status: diskaccess.Unknown, Detail: err.Error()}
		}
		disk = diskCheck(disk.Name, r, d)
		disk.Detail = "if started from here: " + disk.Detail
		return []Check{c, disk}
	}

	const restart = "close this folder's UIs and stop pid %d; the next karya starts it again"
	c.Detail = fmt.Sprintf("running, pid %d", s.pid)
	if v := s.report.Version; v != "" {
		c.Detail += ", karya " + v
	}
	switch {
	case s.err != nil:
		c.Status, c.Detail = Warn, c.Detail+"; "+s.err.Error()
	case s.older || s.noReport:
		c.Status, c.Detail = Warn, c.Detail+", an older build than the one installed"
		c.Fix = "nothing to do: the next karya started in this folder restarts it (a running turn is stopped)"
		if !s.older {
			c.Fix = fmt.Sprintf(restart, s.pid)
		}
	case s.report.Version != d.host.Version:
		c.Status, c.Detail = Warn, c.Detail+"; this karya is "+d.host.Version
		c.Fix = fmt.Sprintf(restart, s.pid)
	}
	if s.err != nil || s.noReport {
		disk.Status, disk.Detail = Warn, "the server could not say"
		if d.goos != "darwin" {
			disk = diskCheck(disk.Name, diskaccess.Result{Status: diskaccess.NotApplicable}, d)
		}
		return []Check{c, disk}
	}
	disk = diskCheck(disk.Name, s.report.Disk, d)
	if disk.Status == Fail {
		// The server keeps the app that first started it, so this shell's
		// permission may be fine while the server's is not.
		if mine := d.disk(); mine.Status == diskaccess.Granted && mine.App != disk.App {
			disk.Detail += ", which started this server"
			disk.Fix = fmt.Sprintf(restart+",\ncharged to %s, which has access", s.pid, mine.App)
		} else {
			disk.Fix += fmt.Sprintf("\nthen "+restart, s.pid)
		}
	}
	return []Check{c, disk}
}

// ---- providers ----------------------------------------------------------

func checkProviders(dir string) Check {
	c := Check{Name: "providers", Status: OK}
	fail := func(detail, fix string) Check {
		c.Status, c.Detail, c.Fix = Fail, detail, fix
		return c
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err.Error(), "")
	}
	reg, err := providers.Load(home, dir)
	if err != nil {
		return fail(err.Error(), "")
	}
	reg.HasSecret = keys.Has
	keys.SetAliases(reg.Secrets)

	var ready, noKey []string
	for _, id := range reg.Ordered() {
		it := providerItem(reg, reg.P[id])
		c.Items = append(c.Items, it)
		switch it.Status {
		case "ready":
			ready = append(ready, id)
		case "key missing":
			noKey = append(noKey, id)
		}
	}

	// The same choice the server makes (core/cli/serve configure).
	if os.Getenv("KARYA_BACKEND_URL") != "" {
		c.Detail = "set by KARYA_BACKEND_URL (not fetched)"
		return c
	}
	if base := os.Getenv("KARYA_BASE_URL"); base != "" {
		if os.Getenv("KARYA_MODEL") == "" {
			return fail("KARYA_BASE_URL is set but KARYA_MODEL is not", "set KARYA_MODEL, or unset KARYA_BASE_URL")
		}
		c.Detail = "model " + os.Getenv("KARYA_MODEL") + " at KARYA_BASE_URL"
		ref := os.Getenv("KARYA_API_KEY")
		if ref == "" {
			ref = os.Getenv("KARYA_API_KEY_ENV")
		}
		if present, known := keys.Present(ref); ref != "" && known && !present {
			return fail(c.Detail+": key missing", "KARYA_API_KEY or KARYA_API_KEY_ENV names a key that is not there")
		}
		return c
	}
	model := os.Getenv("KARYA_MODEL")
	if model == "" {
		model = reg.Model
	}
	if model == "" {
		model = reg.AutoModel()
	}
	if model == "" {
		return fail("no provider is ready: no agent CLI found and no API key", "karya connect, or sign in to an agent CLI (claude, codex, ...)")
	}
	res, err := reg.Resolve(model)
	if err != nil {
		return fail(err.Error(), "")
	}
	c.Detail = "model " + res.Ref()
	if it := providerItem(reg, res.P); it.Status == "key missing" {
		return fail(c.Detail+": "+it.Detail, "karya connect "+res.P.ID)
	} else if it.Status != "ready" && it.Status != "not checked" {
		return fail(c.Detail+": "+it.Detail, "")
	}
	if len(ready) > 0 {
		c.Detail += "; ready: " + strings.Join(ready, ", ")
	}
	if len(noKey) > 0 {
		c.Detail += "; no key: " + strings.Join(noKey, ", ")
	}
	for _, s := range reg.Skipped {
		c.Status = Warn
		c.Detail += "; config skipped: " + s
	}
	return c
}

// providerItem says whether p can be used: ready, key missing, not found
// (its CLI), not checked (its key comes from a command), or not set up. Only
// a key's name is ever mentioned.
func providerItem(reg *providers.Registry, p *providers.Provider) Item {
	it := Item{Name: p.ID, Status: "ready"}
	if p.Kind == providers.KindHTTP && !p.NoKey && p.Key != "" {
		present, known := keys.Present(p.Key)
		switch {
		case !known:
			it.Status, it.Detail = "not checked", "its key comes from a command, which was not run"
			return it
		case !present:
			it.Status, it.Detail = "key missing", keyName(p.Key)+" is not set"
			return it
		}
		it.Detail = "key present: " + keyName(p.Key)
	}
	if ok, why := reg.Ready(p); !ok {
		it.Status, it.Detail = "not ready", why
		if p.Kind != providers.KindHTTP {
			it.Status = "not found"
		}
	}
	return it
}

func keyName(ref string) string {
	return strings.TrimPrefix(strings.TrimSpace(ref), "env:")
}

// ---- MCP servers --------------------------------------------------------

// checkMCP reads the config; it starts and calls nothing.
func checkMCP(dir string, d deps) Check {
	c := Check{Name: "mcp", Status: OK}
	paths, err := loader.DefaultPaths(dir)
	if err != nil {
		c.Status, c.Detail = Fail, err.Error()
		return c
	}
	res := loader.LoadMCP(paths, nil)
	n := map[string]int{}
	for _, s := range res.Servers {
		it := Item{Name: s.Name, Status: "configured", Detail: s.Source}
		switch {
		case s.Config.Disabled != nil && *s.Config.Disabled, s.Config.Enabled != nil && !*s.Config.Enabled:
			it.Status = "disabled"
		case s.Untrusted:
			it.Status = "untrusted"
		case len(s.Config.Command) > 0 && !found(s.Config.Command[0], s.Config.Cwd, dir, d):
			it.Status, it.Detail = "not found", filepath.Base(s.Config.Command[0])+" is not installed or not on PATH ("+s.Source+")"
		}
		n[it.Status]++
		c.Items = append(c.Items, it)
	}
	for _, is := range res.Issues {
		n["skipped"]++
		c.Items = append(c.Items, Item{Name: is.Name, Status: "skipped", Detail: is.String()})
	}
	if len(c.Items) == 0 {
		c.Detail = "none configured"
		return c
	}
	var parts []string
	for _, k := range []string{"configured", "disabled", "untrusted", "not found", "skipped"} {
		if n[k] == 0 {
			continue
		}
		var names []string
		for _, it := range c.Items {
			if it.Status == k {
				name := it.Name
				if name == "" {
					name = it.Detail
				}
				names = append(names, name)
			}
		}
		parts = append(parts, fmt.Sprintf("%d %s (%s)", n[k], k, strings.Join(names, ", ")))
	}
	c.Detail = strings.Join(parts, "; ")
	if n["not found"]+n["skipped"]+n["untrusted"] > 0 {
		c.Status = Warn
	}
	if n["untrusted"] > 0 {
		c.Fix = "read this folder's servers with /mcp list, then /mcp trust"
	}
	return c
}

func found(cmd, cwd, dir string, d deps) bool {
	if strings.ContainsRune(cmd, '/') && !filepath.IsAbs(cmd) {
		if cwd == "" {
			cwd = dir
		} else if !filepath.IsAbs(cwd) {
			cwd = filepath.Join(dir, cwd)
		}
		cmd = filepath.Join(cwd, cmd)
	}
	_, err := d.lookPath(cmd)
	return err == nil
}

// ---- bash and sockets ---------------------------------------------------

func checkBash(d deps) Check {
	c := Check{Name: "bash", Status: OK}
	p, err := d.lookPath("bash")
	switch {
	case err == nil:
		c.Detail = p
	case d.goos == "windows":
		c.Status, c.Detail = Skip, "not on PATH; Karya uses PowerShell here"
	default:
		c.Status, c.Detail, c.Fix = Fail, "not on PATH", "install bash: the bash tool, hooks and the freehand harness need it"
	}
	return c
}

func checkSockets(d deps) Check {
	c := Check{Name: "sockets", Status: OK}
	detail, err := d.host.Sockets()
	c.Detail = detail
	if err != nil {
		c.Status, c.Detail = Warn, "karya ctl cannot reach a UI: "+err.Error()
	}
	return c
}
