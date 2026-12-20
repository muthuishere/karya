package ui

// Custom status line (docs/specs/session-ux.md §3). ~/.karya/tui.json:
//
//	{"statusLine": {"command": "~/bin/my-status"}}
//
// The command runs through the shell with the session as JSON on stdin
// (statusPayload); the first line it prints replaces the built-in footer.
// Only the machine file is read: a folder's .karya/ (a cloned repo) can
// never make Karya run a program. It reruns when what the payload shows
// changes, and the file is re-read then (at most every 2 s), so editing it
// takes effect without a restart.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// StatusLineSettings is the "statusLine" key of ~/.karya/tui.json.
type StatusLineSettings struct {
	Command string `json:"command"`
}

// TUISettingsPath is ~/.karya/tui.json (machine settings, never a folder's).
func TUISettingsPath() string { return tuiConfigPath() }

// readStatusLine reads the command from the machine settings file.
func readStatusLine(path string) (StatusLineSettings, time.Time) {
	var c struct {
		StatusLine StatusLineSettings `json:"statusLine"`
	}
	st, err := os.Stat(path)
	if err != nil {
		return StatusLineSettings{}, time.Time{}
	}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &c)
	}
	c.StatusLine.Command = strings.TrimSpace(c.StatusLine.Command)
	return c.StatusLine, st.ModTime()
}

// statusPayload is the JSON the command reads on stdin.
type statusPayload struct {
	SessionID      string        `json:"session_id"`
	SessionName    string        `json:"session_name"`
	Model          statusModel   `json:"model"`
	Workspace      statusWS      `json:"workspace"`
	Version        string        `json:"version"`
	PermissionMode string        `json:"permission_mode"`
	OutputStyle    statusStyle   `json:"output_style"`
	ContextWindow  statusContext `json:"context_window"`
	Usage          statusUsage   `json:"usage"`
}

type statusModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type statusWS struct {
	CurrentDir  string   `json:"current_dir"`
	ProjectDir  string   `json:"project_dir"`
	AddedDirs   []string `json:"added_dirs"`
	GitWorktree string   `json:"git_worktree,omitempty"`
	Repo        string   `json:"repo,omitempty"`
}

type statusStyle struct {
	Name string `json:"name"`
}

type statusContext struct {
	Used    int `json:"used"`
	Size    int `json:"size,omitempty"`
	Percent int `json:"percent,omitempty"`
}

// statusUsage: plan limits. Karya does not know them yet, so the fields are
// absent (the schema marks all three optional).
type statusUsage struct {
	FiveHour   *float64 `json:"five_hour,omitempty"`
	SevenDay   *float64 `json:"seven_day,omitempty"`
	SpendLimit *float64 `json:"spend_limit,omitempty"`
}

func (m *Model) statusPayload() statusPayload {
	model := m.usage.Model
	display := model
	if _, id, ok := strings.Cut(model, "/"); ok {
		display = id
	}
	mode := m.permMode()
	style := m.ux.style
	if style == "" {
		style = "default"
	}
	p := statusPayload{
		SessionID: m.session, SessionName: m.sessName,
		Model:          statusModel{ID: model, DisplayName: display},
		Version:        Version,
		PermissionMode: mode,
		OutputStyle:    statusStyle{Name: style},
		ContextWindow:  statusContext{Used: m.usage.Context, Size: m.usage.Window},
	}
	if m.usage.Window > 0 {
		p.ContextWindow.Percent = m.usage.Context * 100 / m.usage.Window
	}
	if m.ux.ws == nil {
		ws := gitWorkspace(m.cfg.Dir)
		m.ux.ws = &ws
	}
	p.Workspace = *m.ux.ws
	return p
}

// gitWorkspace reads the folder's git layout from files (no git process):
// the top level, the linked-worktree name, and owner/repo from origin.
func gitWorkspace(dir string) statusWS {
	ws := statusWS{CurrentDir: dir, ProjectDir: dir, AddedDirs: []string{}}
	for d := dir; d != "" && d != filepath.Dir(d); d = filepath.Dir(d) {
		g := filepath.Join(d, ".git")
		st, err := os.Lstat(g)
		if err != nil {
			continue
		}
		ws.ProjectDir = d
		gitDir := g
		if !st.IsDir() { // a linked worktree: "gitdir: <main>/.git/worktrees/<name>"
			b, _ := os.ReadFile(g)
			if gd, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:"); ok {
				gd = strings.TrimSpace(gd)
				if !filepath.IsAbs(gd) {
					gd = filepath.Join(d, gd)
				}
				if filepath.Base(filepath.Dir(gd)) == "worktrees" {
					ws.GitWorktree = filepath.Base(gd)
					gitDir = filepath.Dir(filepath.Dir(gd))
				}
			}
		}
		ws.Repo = originRepo(filepath.Join(gitDir, "config"))
		break
	}
	return ws
}

var remoteURL = regexp.MustCompile(`(?m)^\s*url\s*=\s*(\S+)`)

// originRepo is "owner/name" from the origin remote, or "".
func originRepo(config string) string {
	b, err := os.ReadFile(config)
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.Index(s, `[remote "origin"]`)
	if i < 0 {
		return ""
	}
	s = s[i:]
	if j := strings.Index(s[1:], "\n["); j >= 0 {
		s = s[:j+1]
	}
	mm := remoteURL.FindStringSubmatch(s)
	if mm == nil {
		return ""
	}
	u := strings.TrimSuffix(strings.TrimSuffix(mm[1], "/"), ".git")
	u = strings.ReplaceAll(u, ":", "/")
	parts := strings.Split(u, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// statusLineMsg carries one run's output; gen drops stale runs.
type statusLineMsg struct {
	gen int
	out string
	err error
}

var statusTimeout = 3 * time.Second // a var for tests

// runStatusLine runs the command with the payload on stdin.
func runStatusLine(command, dir string, payload []byte, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
		defer cancel()
		var c *exec.Cmd
		if runtime.GOOS == "windows" {
			c = exec.CommandContext(ctx, "cmd", "/C", command)
		} else {
			c = exec.CommandContext(ctx, "sh", "-c", command)
		}
		c.Dir = dir
		c.Stdin = bytes.NewReader(payload)
		// A child left running ("sleep 9; echo x") keeps stdout open after the
		// shell is killed: stop waiting for it shortly after the timeout.
		c.WaitDelay = 200 * time.Millisecond
		var out bytes.Buffer
		c.Stdout = &out
		err := c.Run()
		return statusLineMsg{gen: gen, out: out.String(), err: err}
	}
}

// statusRefresh starts a run when the payload or the settings changed.
func (m *Model) statusRefresh() tea.Cmd {
	u := &m.ux
	if u.settingsPath == "" {
		return nil
	}
	now := time.Now()
	if now.Sub(u.checked) >= 2*time.Second || u.checked.IsZero() {
		u.checked = now
		if sl, mt := readStatusLine(u.settingsPath); !mt.Equal(u.mtime) || sl.Command != u.status.Command {
			u.mtime, u.status = mt, sl
			u.lastPayload = nil // settings changed: restart
			if sl.Command == "" {
				u.statusOut = ""
			}
		}
	}
	if u.status.Command == "" {
		return nil
	}
	b, _ := json.Marshal(m.statusPayload())
	if bytes.Equal(b, u.lastPayload) {
		return nil
	}
	u.lastPayload = b
	u.statusGen++
	return runStatusLine(expandHome(u.status.Command), m.cfg.Dir, b, u.statusGen)
}

// expandHome: the Unix shell expands "~" itself; cmd.exe does not.
func expandHome(cmd string) string {
	if runtime.GOOS != "windows" {
		return cmd
	}
	if rest, ok := strings.CutPrefix(cmd, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, rest)
		}
	}
	return cmd
}

var (
	sgrRe  = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	escRe  = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
	ctrlRe = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)
)

// cleanStatus keeps the first line and colour (SGR) codes only: no cursor
// moves, titles or other escapes from the command reach the screen.
func cleanStatus(s string) string {
	s, _, _ = strings.Cut(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var keep []string
	s = sgrRe.ReplaceAllStringFunc(s, func(x string) string {
		keep = append(keep, x)
		return "\x00SGR\x00"
	})
	s = escRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\x00SGR\x00", "")
	s = strings.ReplaceAll(s, "\t", " ") // a tab's width is the terminal's guess, not ours
	s = ctrlRe.ReplaceAllString(s, "")
	for _, k := range keep {
		s = strings.Replace(s, "", k, 1)
	}
	return strings.TrimRight(s, " ")
}

// customStatus is the command's line as the footer, if one is set and has run.
func (m *Model) customStatus() (string, bool) {
	if m.ux.status.Command == "" || m.ux.statusOut == "" {
		return "", false
	}
	w := m.outer
	if w == 0 {
		w = m.w
	}
	bg := lipgloss.NewStyle().Background(footerBg)
	line := bg.Render(strings.Repeat(" ", margin)) + ansi.Truncate(m.ux.statusOut, max(1, w-margin*2), "…")
	return line + "\x1b[0m" + bg.Render(strings.Repeat(" ", max(0, w-ansi.StringWidth(line)))), true
}
