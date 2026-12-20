package server

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// The grep and glob builtins are shadowed here (like read): Karya's own state
// folder (.karya: sessions, prompt snapshots) never shows up in a result. A
// saved prompt snapshot is one 3 MB line, and session logs repeat every
// earlier tool output, so a search over the folder root used to return them.

// stateRefetch is how many more results a search fetches when state-folder
// lines took the room its limit left.
const stateRefetch = 5_000

// inState: rel (a /-separated path) is inside a .karya folder.
func inState(rel string) bool {
	return rel == ".karya" || strings.HasPrefix(rel, ".karya/") || strings.Contains(rel, "/.karya/")
}

// searchTool wraps the grep or glob builtin; root is the session folder.
func searchTool(t tn.Tool, root string) tn.Tool {
	run := t.Execute
	grep := t.Name == "grep"
	key := "include" // the glob argument a brace may sit in
	if !grep {
		key = "pattern"
	}
	t.Execute = func(args map[string]any, tc *tn.ToolContext) (tn.ToolResult, error) {
		if args == nil {
			args = map[string]any{}
		}
		dir := searchDir(root, args)
		limit := 100
		if l, ok := args["limit"].(float64); ok {
			limit = int(l)
		}
		g, _ := args[key].(string)
		alts, err := expandBraces(g)
		if err != nil {
			return tn.ToolResult{IsError: true, Output: fmt.Sprintf("%s: %s %q: %v. Make one call per alternative, or use one broader glob such as **/*.rs.", t.Name, key, g, err)}, nil
		}
		if len(alts) > 1 { // the builtin matches braces literally: one run per alternative
			return searchEach(run, args, tc, dir, limit, key, alts, grep)
		}
		if !grep {
			paths, total, res, changed, err := globRun(run, args, tc, limit)
			if err != nil || res.IsError || !changed {
				return res, err
			}
			return globResult(paths, total, limit), nil
		}
		blocks, total, res, changed, err := grepRun(run, args, tc, dir, limit)
		if err != nil || res.IsError || !changed {
			return res, err
		}
		return grepResult(blocks, total, limit, withContext(args)), nil
	}
	return t
}

// maxBraceAlts bounds how many runs one brace glob may expand to.
const maxBraceAlts = 32

// expandBraces expands {a,b} alternation (nested too) the way a shell does:
// "*.{md,rs}" is "*.md" and "*.rs". A glob without a brace group, with an
// unbalanced brace or with a group holding no comma is returned as is.
func expandBraces(g string) ([]string, error) {
	open := strings.IndexByte(g, '{')
	if open < 0 {
		return []string{g}, nil
	}
	depth, end := 0, -1
	var cuts []int // top-level commas
	for i := open; i < len(g) && end < 0; i++ {
		switch g[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				end = i
			}
		case ',':
			if depth == 1 {
				cuts = append(cuts, i)
			}
		}
	}
	if end < 0 || len(cuts) == 0 {
		if end < 0 {
			return []string{g}, nil
		}
		rest, err := expandBraces(g[end+1:]) // a literal {x}; later groups still expand
		if err != nil {
			return nil, err
		}
		for i := range rest {
			rest[i] = g[:end+1] + rest[i]
		}
		return rest, nil
	}
	var out []string
	from := open + 1
	for _, c := range append(cuts, end) {
		more, err := expandBraces(g[:open] + g[from:c] + g[end+1:])
		if err != nil {
			return nil, err
		}
		for _, m := range more {
			if !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
		if len(out) > maxBraceAlts {
			return nil, fmt.Errorf("brace expansion gives more than %d globs", maxBraceAlts)
		}
		from = c + 1
	}
	return out, nil
}

// searchEach runs the search once per glob alternative and merges the
// results in the builtin's order, each file once.
func searchEach(run func(map[string]any, *tn.ToolContext) (tn.ToolResult, error), args map[string]any, tc *tn.ToolContext, dir string, limit int, key string, alts []string, grep bool) (tn.ToolResult, error) {
	var paths []string
	var blocks []hitBlock
	total := 0
	seen := map[string]bool{}
	for _, alt := range alts {
		a := withLimit(args, limit)
		a[key] = alt
		if !grep {
			ps, n, res, _, err := globRun(run, a, tc, limit)
			if err != nil || res.IsError {
				return res, err
			}
			total += n
			for _, p := range ps {
				if seen[p] {
					total--
					continue
				}
				seen[p] = true
				paths = append(paths, p)
			}
			continue
		}
		bs, n, res, _, err := grepRun(run, a, tc, dir, limit)
		if err != nil || res.IsError {
			return res, err
		}
		total += n
		for _, b := range bs {
			k := strings.Join(b.lines, "\n")
			if seen[k] {
				total -= b.matches()
				continue
			}
			seen[k] = true
			blocks = append(blocks, b)
		}
	}
	if !grep {
		sort.Strings(paths)
		return globResult(paths, total, limit), nil
	}
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i].path != blocks[j].path {
			return blocks[i].path < blocks[j].path
		}
		return blocks[i].line < blocks[j].line
	})
	return grepResult(blocks, total, limit, withContext(args)), nil
}

// searchDir is the folder a search walks, as the builtin resolves it.
func searchDir(root string, args map[string]any) string {
	p, _ := args["path"].(string)
	switch {
	case p == "":
		return root
	case filepath.IsAbs(p):
		return p
	}
	return filepath.Join(root, p)
}

// metaInt reads an int the builtin put in metadata (in process or decoded).
func metaInt(m map[string]any, k string) (int, bool) {
	switch v := m[k].(type) {
	case int:
		return v, true
	case float64:
		return int(v), true
	}
	return 0, false
}

// withLimit is args with limit set to n.
func withLimit(args map[string]any, n int) map[string]any {
	a := make(map[string]any, len(args)+1)
	for k, v := range args {
		a[k] = v
	}
	a["limit"] = float64(n)
	return a
}

// globRun runs glob and drops state paths. changed=false: res is the
// builtin's own result and can be returned as is.
func globRun(run func(map[string]any, *tn.ToolContext) (tn.ToolResult, error), args map[string]any, tc *tn.ToolContext, limit int) (paths []string, total int, res tn.ToolResult, changed bool, err error) {
	for refetched := false; ; refetched = true {
		res, err = run(args, tc)
		if err != nil || res.IsError {
			return nil, 0, res, false, err
		}
		got := splitLines(res.Output)
		paths = paths[:0]
		for _, p := range got {
			if !inState(p) {
				paths = append(paths, p)
			}
		}
		removed := len(got) - len(paths)
		if removed == 0 {
			return paths, len(paths), res, refetched, nil
		}
		if refetched || len(got) < limit { // nothing was cut by the limit
			return paths, len(paths), res, true, nil
		}
		args = withLimit(args, limit+stateRefetch)
	}
}

func globResult(paths []string, total, limit int) tn.ToolResult {
	if len(paths) > limit {
		paths = paths[:limit]
	}
	meta := map[string]any{"count": len(paths)}
	if total > len(paths) {
		meta["truncated"], meta["total"] = true, total
	}
	return tn.ToolResult{Output: strings.Join(paths, "\n"), Metadata: meta}
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// hitBlock is one group of grep output lines: one match line, or with
// context a group the builtin separates with "--" (always one file).
type hitBlock struct {
	path  string
	line  int
	lines []string
	match []bool // per line: a match line (path:N:text), else context
}

func (b hitBlock) matches() int {
	n := 0
	for _, m := range b.match {
		if m {
			n++
		}
	}
	return n
}

// hitSep finds the ":N:" (match) or "-N-" (context) after a grep line's path.
var hitSep = regexp.MustCompile(`[:-][0-9]+[:-]`)

// hitPath is the path of one grep output line: the prefix before the first
// ":N:" or "-N-" that names a file under dir, so line text that mentions a
// path never counts.
func hitPath(dir, line string, seen map[string]bool) (path string, n int, match bool) {
	for _, l := range hitSep.FindAllStringIndex(line, -1) {
		if l[0] == 0 || line[l[0]] != line[l[1]-1] {
			continue
		}
		p := line[:l[0]]
		isFile, known := seen[p]
		if !known {
			fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p)))
			isFile = err == nil && fi.Mode().IsRegular()
			seen[p] = isFile
		}
		if isFile {
			n, _ = strconv.Atoi(line[l[0]+1 : l[1]-1])
			return p, n, line[l[0]] == ':'
		}
	}
	return "", 0, false
}

// withContext: the call asked for context lines (output in "--" groups).
func withContext(args map[string]any) bool {
	for _, k := range []string{"context", "before", "after"} {
		if n, _ := args[k].(float64); n > 0 {
			return true
		}
	}
	return false
}

// grepBlocks splits grep output into blocks.
func grepBlocks(dir, out string, grouped bool) []hitBlock {
	var blocks []hitBlock
	seen := map[string]bool{}
	fresh := true
	for _, l := range splitLines(out) {
		if l == "--" {
			fresh = true
			continue
		}
		p, n, match := hitPath(dir, l, seen)
		if !grouped {
			match = true // every line is a match without context
		}
		if fresh || !grouped {
			blocks = append(blocks, hitBlock{path: p, line: n})
			fresh = false
		}
		b := &blocks[len(blocks)-1]
		b.lines = append(b.lines, l)
		b.match = append(b.match, match)
	}
	return blocks
}

// grepRun runs grep and drops state-folder blocks. changed=false: res is the
// builtin's own result and can be returned as is.
func grepRun(run func(map[string]any, *tn.ToolContext) (tn.ToolResult, error), args map[string]any, tc *tn.ToolContext, dir string, limit int) (blocks []hitBlock, total int, res tn.ToolResult, changed bool, err error) {
	grouped := withContext(args)
	for refetched := false; ; refetched = true {
		res, err = run(args, tc)
		if err != nil || res.IsError {
			return nil, 0, res, false, err
		}
		blocks = blocks[:0]
		removed := 0
		for _, b := range grepBlocks(dir, res.Output, grouped) {
			if inState(b.path) {
				removed += b.matches()
				continue
			}
			blocks = append(blocks, b)
		}
		var ok bool
		if total, ok = metaInt(res.Metadata, "total"); !ok {
			total, _ = metaInt(res.Metadata, "count")
		}
		if removed == 0 {
			return blocks, total, res, refetched, nil
		}
		total -= removed
		cut, _ := res.Metadata["truncated"].(bool)
		if refetched || !cut {
			return blocks, total, res, true, nil
		}
		args = withLimit(args, min(total+removed, limit+stateRefetch))
	}
}

// grepResult renders blocks in the builtin's format, cut to limit matches.
func grepResult(blocks []hitBlock, total, limit int, grouped bool) tn.ToolResult {
	var out []string
	count := 0
done:
	for i, b := range blocks {
		start := len(out)
		if grouped && i > 0 {
			out = append(out, "--")
		}
		matched := false
		for j, l := range b.lines {
			if b.match[j] {
				if count == limit {
					if !matched { // no context lines without their match
						out = out[:start]
					}
					break done
				}
				count++
				matched = true
			}
			out = append(out, l)
		}
	}
	meta := map[string]any{"count": count}
	if total = max(total, count); total > count {
		meta["truncated"], meta["total"] = true, total
	}
	return tn.ToolResult{Output: strings.Join(out, "\n"), Metadata: meta}
}
