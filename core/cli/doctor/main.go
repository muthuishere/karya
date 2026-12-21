// Command karya doctor: is this folder's setup right, and if not, what to do.
//
//	karya doctor [--json] [--dir DIR] [--open-settings]
//
// It only looks. It never starts, stops or restarts a server, never reads a
// key's value and never runs a configured command. Every check runs on its
// own with a time limit, so one that hangs costs a warning, not the command.
// Exit 0 nothing failed (warnings are allowed), 1 a check failed, 2 usage.
package doctor

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/diskaccess"
)

const usage = "usage: karya doctor [--json] [--dir DIR] [--open-settings]"

// Check statuses. Only Fail makes the exit code 1.
const (
	OK   = "ok"
	Warn = "warn"
	Fail = "fail"
	Skip = "skip" // does not apply here
)

// Check is one line of the report.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
	// App is the app macOS charges file access to (the disk checks).
	App   string `json:"app,omitempty"`
	Items []Item `json:"items,omitempty"`
}

// Item is one provider or MCP server.
type Item struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Report is what --json prints.
type Report struct {
	OK      bool    `json:"ok"`
	Version string  `json:"version"`
	OS      string  `json:"os"`
	Folder  string  `json:"folder"`
	Checks  []Check `json:"checks"`
}

// Host is what the karya binary knows and this package does not.
type Host struct {
	Version string
	Sockets func() (detail string, err error) // can a UI open its control socket
}

// deps are the parts a test replaces.
type deps struct {
	host         Host
	goos         string
	limit        time.Duration // per check
	disk         func() diskaccess.Result
	diskAsServer func(dir string) (diskaccess.Result, error)
	survives     func(app string) (survives, known bool)
	server       func(dir string) serverState
	openSettings func() error
	lookPath     func(string) (string, error)
}

// Main runs karya doctor.
func Main(args []string, h Host) int {
	if len(args) == 1 && args[0] == probeArg {
		json.NewEncoder(os.Stdout).Encode(diskaccess.Check())
		return 0
	}
	return run(args, realDeps(h), os.Stdout, os.Stderr)
}

func run(args []string, d deps, out, errw io.Writer) int {
	fl := flag.NewFlagSet("karya doctor", flag.ContinueOnError)
	fl.SetOutput(errw)
	fl.Usage = func() { fmt.Fprintln(errw, usage) }
	asJSON := fl.Bool("json", false, "print one JSON object")
	dir := fl.String("dir", ".", "the folder to check")
	open := fl.Bool("open-settings", false, "open the Full Disk Access page of System Settings (macOS)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintln(errw, usage)
		return 2
	}
	abs, err := filepath.Abs(*dir)
	if err == nil {
		var st os.FileInfo
		if st, err = os.Stat(abs); err == nil && !st.IsDir() {
			err = fmt.Errorf("%s is not a folder", abs)
		}
	}
	if err != nil {
		fmt.Fprintln(errw, "karya doctor:", err)
		return 2
	}

	r := examine(abs, d)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false) // the fixes read "System Settings > ..."
		enc.SetIndent("", "  ")
		enc.Encode(r)
	} else {
		print(out, r)
	}
	if *open {
		if d.goos != "darwin" {
			fmt.Fprintln(errw, "karya doctor: --open-settings does nothing here: only macOS has Full Disk Access")
		} else if err := d.openSettings(); err != nil {
			fmt.Fprintln(errw, "karya doctor: open System Settings:", err)
		}
	}
	if !r.OK {
		return 1
	}
	return 0
}

// step is a group of checks that share their work. names are reported as
// unanswered when it runs past the limit.
type step struct {
	names []string
	run   func() []Check
}

func examine(dir string, d deps) Report {
	steps := []step{
		{[]string{"version"}, func() []Check { return []Check{checkVersion(d)} }},
		{[]string{"disk_access"}, func() []Check { return []Check{checkDisk(d)} }},
		{[]string{"server", "server_disk_access"}, func() []Check { return checkServer(dir, d) }},
		{[]string{"providers"}, func() []Check { return []Check{checkProviders(dir)} }},
		{[]string{"mcp"}, func() []Check { return []Check{checkMCP(dir, d)} }},
		{[]string{"bash"}, func() []Check { return []Check{checkBash(d)} }},
		{[]string{"sockets"}, func() []Check { return []Check{checkSockets(d)} }},
	}
	got := make([][]Check, len(steps))
	var wg sync.WaitGroup
	for i, s := range steps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done := make(chan []Check, 1)
			go func() { done <- s.run() }()
			t := time.NewTimer(d.limit)
			defer t.Stop()
			select {
			case got[i] = <-done:
			case <-t.C:
				for _, n := range s.names {
					got[i] = append(got[i], Check{Name: n, Status: Warn, Detail: fmt.Sprintf("no answer in %v", d.limit)})
				}
			}
		}()
	}
	wg.Wait()
	r := Report{OK: true, Version: d.host.Version, OS: d.goos + "/" + runtime.GOARCH, Folder: dir}
	for _, cs := range got {
		for _, c := range cs {
			r.OK = r.OK && c.Status != Fail
			r.Checks = append(r.Checks, c)
		}
	}
	return r
}

var labels = map[string]string{"disk_access": "disk access", "server_disk_access": "server disk access"}

func print(w io.Writer, r Report) {
	fmt.Fprintf(w, "karya doctor  %s\n\n", r.Folder)
	n := map[string]int{}
	diskFix := ""
	for _, c := range r.Checks {
		n[c.Status]++
		if c.Name == "disk_access" {
			diskFix = c.Fix
		} else if rest, same := strings.CutPrefix(c.Fix, diskFix); same && diskFix != "" {
			c.Fix = "as for disk access" + rest
		}
		label := labels[c.Name]
		if label == "" {
			label = c.Name
		}
		mark := c.Status
		if c.Status == Fail {
			mark = "FAIL"
		}
		fmt.Fprintf(w, "%-5s %-19s %s\n", mark, label, c.Detail)
		if c.Fix != "" {
			fmt.Fprintf(w, "%-5s %-19s fix: %s\n", "", "", strings.ReplaceAll(c.Fix, "\n", "\n"+strings.Repeat(" ", 26)))
		}
	}
	s := "s"
	if n[Warn] == 1 {
		s = ""
	}
	fmt.Fprintf(w, "\n%d failed, %d warning%s\n", n[Fail], n[Warn], s)
}
