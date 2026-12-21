// Package usage is `karya usage clean`: it takes the rows Karya's own tests
// left in the usage ledger (~/.karya/usage) out of it.
package usage

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/muthuishere/karya/core/server"
)

const help = `usage: karya usage clean [--apply]

Finds the rows that Karya's own test runs wrote into the usage ledger
(~/.karya/usage), and shows them. With --apply it removes them; each changed
file is first moved to ~/.karya/usage/backup. Running servers can stay up.

A row counts as a test's only when its folder is one "go test" makes, such as
/tmp/TestName123/001. Every other row is kept.
`

// Main runs the command.
func Main(args []string) int { return Run(args, os.Stdout, os.Stderr) }

// Run is Main with its outputs given. Exit 0 ok, 1 failed, 2 bad usage.
func Run(args []string, out, errw io.Writer) int {
	apply := false
	for i, a := range args {
		switch {
		case a == "-h" || a == "--help" || a == "help":
			fmt.Fprint(out, help)
			return 0
		case i == 0 && a == "clean":
		case i > 0 && a == "--apply":
			apply = true
		default:
			fmt.Fprintf(errw, "karya usage: unknown argument %q\n\n%s", a, help)
			return 2
		}
	}
	if len(args) == 0 {
		fmt.Fprint(errw, help)
		return 2
	}
	files, err := server.CleanUsageLedger(apply)
	total := 0
	for _, f := range files {
		total += f.Test
		fmt.Fprintf(out, "%s: %d of %d rows are from tests%s\n", f.Path, f.Test, f.Rows, models(f.Models))
		if f.Backup != "" {
			fmt.Fprintf(out, "  removed; the file as it was: %s\n", f.Backup)
		}
	}
	if err != nil {
		fmt.Fprintln(errw, "karya usage clean:", err)
		return 1
	}
	switch {
	case total == 0:
		fmt.Fprintln(out, "No test rows in the usage ledger.")
	case !apply:
		fmt.Fprintln(out, "Nothing was changed. Run `karya usage clean --apply` to remove them.")
	}
	return 0
}

// models is " (claude-test 40, fake 8)", most first; "" for none.
func models(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if m[names[i]] != m[names[j]] {
			return m[names[i]] > m[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = fmt.Sprintf("%s %d", n, m[n])
	}
	return " (" + strings.Join(parts, ", ") + ")"
}
