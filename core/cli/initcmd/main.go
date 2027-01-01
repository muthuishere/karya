// Command karya init: show what Karya already uses from other agents, copy
// the rest into ~/.karya/extensions/imported, and write a default model into
// ~/.karya/karya.json when no config has one.
//
//	karya init [--yes] [--dry-run] [--json]
//
// Exit 0 done or nothing to do, 1 failed or declined, 2 usage.
package initcmd

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/muthuishere/karya/core/importer"
	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/providers"
)

const usage = "usage: karya init [--yes] [--dry-run] [--json]"

// Main runs karya init.
func Main(args []string) int {
	env, err := machine()
	if err != nil {
		fmt.Fprintln(os.Stderr, "karya init:", err)
		return 1
	}
	return run(args, env, term.IsTerminal(int(os.Stdin.Fd())), os.Stdin, os.Stdout, os.Stderr)
}

func machine() (importer.Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return importer.Env{}, err
	}
	root, err := os.Getwd()
	if err != nil {
		return importer.Env{}, err
	}
	if reg, err := providers.Load(home, root); err == nil {
		keys.SetAliases(reg.Secrets)
	}
	client := &http.Client{Timeout: 700 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
	return importer.Env{
		Home: home, Root: root, Getenv: os.Getenv, LookPath: exec.LookPath, HasKey: keys.Has,
		AutoModel: (*providers.Registry).AutoModel,
		Reachable: func(url string) bool {
			res, err := client.Get(url)
			if err != nil {
				return false
			}
			res.Body.Close()
			return res.StatusCode == http.StatusOK
		},
	}, nil
}

func run(args []string, env importer.Env, tty bool, in io.Reader, out, errw io.Writer) int {
	fl := flag.NewFlagSet("karya init", flag.ContinueOnError)
	fl.SetOutput(errw)
	yes := fl.Bool("yes", false, "import without asking")
	dry := fl.Bool("dry-run", false, "only report")
	asJSON := fl.Bool("json", false, "report as one JSON object; writes nothing")
	if err := fl.Parse(args); err != nil || fl.NArg() > 0 {
		fmt.Fprintln(errw, usage)
		return 2
	}
	r, err := importer.Scan(env)
	if err != nil {
		fmt.Fprintln(errw, "karya init:", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			fmt.Fprintln(errw, "karya init:", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(out, r.Text())
	switch {
	case *dry:
		fmt.Fprintln(out, "\nDry run: nothing written.")
		return 0
	case !r.Changes():
		return 0
	case !*yes && !tty:
		fmt.Fprintln(out, "\nNothing written. Run karya init --yes to import.")
		return 0
	case !*yes:
		fmt.Fprint(out, "\nWrite these changes? [y/N] ")
		line, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Nothing written.")
			return 1
		}
	}
	if err := importer.Apply(env, r); err != nil {
		fmt.Fprintln(errw, "karya init:", err)
		return 1
	}
	fmt.Fprintln(out, "\nDone. Karya reads it the next time its server starts.")
	if r.Model != "" {
		fmt.Fprintf(out, "Default model: %s, in %s. Change it there, or pick another with /models.\n", r.Model, r.Config)
	}
	if len(r.Import) > 0 {
		fmt.Fprintf(out, "Imported into %s. Delete that folder to undo.\n", r.Target)
	}
	return 0
}
