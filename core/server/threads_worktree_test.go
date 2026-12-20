package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("seed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return dir
}

func TestPhase3aWorktreeIsolationArchiveAndManifest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := initTempGitRepo(t)

	// Fake LLM: if prompt starts with "WRITE:", calls write tool on note.txt with the payload;
	// otherwise replies immediately.
	var step atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		last := req.Messages[len(req.Messages)-1]
		if last["role"] == "tool" {
			writeSSEText(w, "m", "wrote-ok", 10, 4)
			return
		}
		prompt, _ := last["content"].(string)
		if payload, ok := strings.CutPrefix(prompt, "WRITE:"); ok {
			n := step.Add(1)
			argsJSON, _ := json.Marshal(map[string]any{"path": "note.txt", "content": payload})
			writeSSEToolCall(w, "m", "w_"+string(rune('0'+n)), "write", string(argsJSON))
			return
		}
		writeSSEText(w, "m", "clean-done", 10, 4)
	}))
	defer llm.Close()

	e := &Toolnexus{
		root:     repo,
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	e.threadMgr().childTools = tn.SelectBuiltins(tn.BuiltinsConfig{BaseDir: repo, NotebookEdit: true})

	ti := &turnInfo{session: "sess-wt", p: e.provider, h: TurnHooks{Mode: ModeBypass}}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	spawn := e.threadSpawnTool([]string{"general", "explore"})
	archive := e.threadArchiveTool()

	// 1. Two isolated writer threads do not collide and leave main repo untouched.
	rA, err := spawn.Execute(map[string]any{
		"name": "writer-a", "isolation": ThreadIsolationWorktree, "background": false, "prompt": "WRITE:from-A",
	}, &tn.ToolContext{Ctx: ctx, CallID: "cA"})
	if err != nil || rA.IsError {
		t.Fatalf("writer-a: err=%v res=%+v", err, rA)
	}
	rB, err := spawn.Execute(map[string]any{
		"name": "writer-b", "isolation": ThreadIsolationWorktree, "background": false, "prompt": "WRITE:from-B",
	}, &tn.ToolContext{Ctx: ctx, CallID: "cB"})
	if err != nil || rB.IsError {
		t.Fatalf("writer-b: err=%v res=%+v", err, rB)
	}

	teA, _ := e.findThread("sess-wt", "writer-a")
	teB, _ := e.findThread("sess-wt", "writer-b")
	wtA, wtB := teA.meta.Worktree, teB.meta.Worktree
	if wtA == "" || wtB == "" || wtA == wtB || wtA == repo {
		t.Fatalf("expected distinct worktree paths: wtA=%q wtB=%q repo=%q", wtA, wtB, repo)
	}
	bA, _ := os.ReadFile(filepath.Join(wtA, "note.txt"))
	bB, _ := os.ReadFile(filepath.Join(wtB, "note.txt"))
	if string(bA) != "from-A" || string(bB) != "from-B" {
		t.Fatalf("worktrees collided: A=%q B=%q", string(bA), string(bB))
	}
	if _, err := os.Stat(filepath.Join(repo, "note.txt")); err == nil {
		t.Fatal("main repo should not have note.txt from isolated worktrees")
	}

	// 2. Clean isolated thread: archive removes its worktree.
	rClean, err := spawn.Execute(map[string]any{
		"name": "clean-wt", "isolation": ThreadIsolationWorktree, "background": false, "prompt": "just inspect",
	}, &tn.ToolContext{Ctx: ctx, CallID: "cClean"})
	if err != nil || rClean.IsError {
		t.Fatalf("clean-wt: err=%v res=%+v", err, rClean)
	}
	teClean, _ := e.findThread("sess-wt", "clean-wt")
	wtClean := teClean.meta.Worktree
	archClean, _ := archive.Execute(map[string]any{"thread": "clean-wt"}, &tn.ToolContext{Ctx: ctx, CallID: "aClean"})
	if archClean.IsError || !strings.Contains(archClean.Output, "Removed unchanged worktree") {
		t.Fatalf("archive clean should remove worktree: %+v", archClean)
	}
	if _, err := os.Stat(wtClean); !os.IsNotExist(err) {
		t.Fatalf("expected clean worktree %q to be removed", wtClean)
	}

	// 3. Dirty isolated thread: archive keeps worktree and surfaces path + branch.
	archDirty, _ := archive.Execute(map[string]any{"thread": "writer-a"}, &tn.ToolContext{Ctx: ctx, CallID: "aDirty"})
	if archDirty.IsError || !strings.Contains(archDirty.Output, wtA) || !strings.Contains(archDirty.Output, teA.meta.Branch) {
		t.Fatalf("archive dirty should keep and surface path+branch: %+v", archDirty)
	}
	if _, err := os.Stat(wtA); err != nil {
		t.Fatalf("expected dirty worktree %q to remain: %v", wtA, err)
	}

	// 4. Shared thread uses repo cwd directly.
	rSh, _ := spawn.Execute(map[string]any{
		"name": "shared-w", "isolation": ThreadIsolationShared, "background": false, "prompt": "WRITE:from-shared",
	}, &tn.ToolContext{Ctx: ctx, CallID: "cSh"})
	if rSh.IsError {
		t.Fatalf("shared writer: %+v", rSh)
	}
	if bSh, _ := os.ReadFile(filepath.Join(repo, "note.txt")); string(bSh) != "from-shared" {
		t.Fatalf("shared thread did not write in repo cwd: %q", string(bSh))
	}

	// 5. Manifest round-trip after reload preserves worktree + branch + isolation.
	e.threadMgr().mu.Lock()
	e.threadMgr().sessions = map[string]*sessionThreads{}
	e.threadMgr().mu.Unlock()
	reloaded, err := e.findThread("sess-wt", "writer-b")
	if err != nil {
		t.Fatalf("reload writer-b: %v", err)
	}
	if reloaded.meta.Worktree != wtB || reloaded.meta.Branch == "" || reloaded.meta.Isolation != ThreadIsolationWorktree {
		t.Fatalf("manifest reload lost worktree metadata: %+v", reloaded.meta)
	}

	// 6. Non-git directory refuses loudly (no fallback to shared).
	nonGit := t.TempDir()
	eNG := &Toolnexus{root: nonGit, store: tn.NewInMemoryConversationStore(), provider: e.provider}
	spawnNG := eNG.threadSpawnTool([]string{"general"})
	rNG, _ := spawnNG.Execute(map[string]any{
		"name": "bad-wt", "isolation": ThreadIsolationWorktree, "background": false, "prompt": "hi",
	}, &tn.ToolContext{Ctx: ctx, CallID: "cNG"})
	if !rNG.IsError || !strings.Contains(strings.ToLower(rNG.Output), "worktree") {
		t.Fatalf("expected loud refusal on non-git repo, got: %+v", rNG)
	}

	// Cleanup dirty worktrees created by test.
	_ = os.RemoveAll(wtA)
	_ = os.RemoveAll(wtB)
}

func TestPhase3cPostTurnVerifyGatePassAndFail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEText(w, "m", "edit done", 10, 4)
	}))
	defer llm.Close()

	e := &Toolnexus{
		root:     t.TempDir(),
		store:    tn.NewInMemoryConversationStore(),
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "m", KeyValue: "k"},
		maxTurns: 4,
	}
	ti := &turnInfo{session: "sess-ver", p: e.provider}
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	spawn := e.threadSpawnTool([]string{"general"})

	// Passing verify command.
	rPass, err := spawn.Execute(map[string]any{
		"name": "v-pass", "background": false, "verify": "echo all-green", "prompt": "do work",
	}, &tn.ToolContext{Ctx: ctx, CallID: "vp"})
	if err != nil || rPass.IsError || !strings.Contains(rPass.Output, "verify=pass") {
		t.Fatalf("expected verify=pass, got err=%v res=%+v", err, rPass)
	}
	teP, _ := e.findThread("sess-ver", "v-pass")
	if teP.meta.VerifyStatus != "pass" {
		t.Fatalf("manifest VerifyStatus = %q, want pass", teP.meta.VerifyStatus)
	}

	// Failing verify command.
	rFail, err := spawn.Execute(map[string]any{
		"name": "v-fail", "background": false, "verify": "echo broke >&2; exit 1", "prompt": "do work",
	}, &tn.ToolContext{Ctx: ctx, CallID: "vf"})
	if err != nil || rFail.IsError || !strings.Contains(rFail.Output, "verify=fail") {
		t.Fatalf("expected verify=fail recorded cleanly, got err=%v res=%+v", err, rFail)
	}
	teF, _ := e.findThread("sess-ver", "v-fail")
	if teF.meta.VerifyStatus != "fail" || !strings.Contains(teF.meta.VerifyOutput, "broke") {
		t.Fatalf("manifest VerifyStatus=%q VerifyOutput=%q", teF.meta.VerifyStatus, teF.meta.VerifyOutput)
	}
}
