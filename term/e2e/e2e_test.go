// Package e2e drives the shipping `karya` binary end to end, one provider
// kind at a time, the way a user would: a machine config in $HOME, a folder,
// `karya -p`, the per-folder server started on demand.
//
// The fakes are this test binary itself (TestMain switches on an env var):
// an ACP agent, an NDJSON exec adapter and a plain text CLI. The HTTP model
// is an in-process server. Nothing here touches the network or a paid model.
//
//	go test ./e2e -v                    # fakes only
//	KARYA_E2E_LIVE="opencode/opencode-go/beam-free,claude/default" go test ./e2e -run Live -v
//
// The live tier uses your real $HOME (your logins and karya.json) and costs
// whatever those agents cost; it is skipped unless KARYA_E2E_LIVE is set.
package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/providers"
)

func TestMain(m *testing.M) {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "crossmem" {
		fakeCrossmem(os.Args[1:])
	}
	if len(os.Args) > 2 && os.Args[1] == "fake-hook" {
		fakeHook(os.Args[2], os.Args[3:])
	}
	switch os.Getenv("KARYA_FAKE") {
	case "acp", "acpvision":
		fakeACP()
		os.Exit(0)
	case "ndjson":
		fakeNDJSON()
		os.Exit(0)
	case "text":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Printf("argv=%s stdin=%s", strings.Join(os.Args[1:], " "), b)
		os.Exit(0)
	case "mcp":
		fakeMCP()
		os.Exit(0)
	case "mcpmany":
		fakeMCPMany()
		os.Exit(0)
	case "textfail":
		fmt.Fprintln(os.Stderr, "boom: the cli broke")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

// ---- fakes --------------------------------------------------------------

// fakeMCP is a stdio MCP server with one tool, lookup_ticket. Each call is
// appended to $KARYA_FAKE_MCP_LOG, so a test can tell a real call from a
// refused one.
func fakeMCP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || m.ID == nil {
			continue // a notification
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "tracker", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup_ticket", "description": "Look up a ticket by id.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}}}}
		case "tools/call":
			id := fmt.Sprint(m.Params.Arguments["id"])
			if f, err := os.OpenFile(os.Getenv("KARYA_FAKE_MCP_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintln(f, m.Params.Name, id)
				f.Close()
			}
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ticket " + id + ": the widget must be blue"}}}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		fmt.Println(string(out))
	}
}

// fakeACP speaks enough ACP to show what Karya sent it: the session mode,
// the model, and, for a prompt containing EDIT, the user's answer to a
// permission request.
func fakeACP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)
	out := json.NewEncoder(os.Stdout)
	send := func(v map[string]any) { v["jsonrpc"] = "2.0"; out.Encode(v) }
	mode, model := "-", "-"
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ModeID  string                                        `json:"modeId"`
				ModelID string                                        `json:"modelId"`
				Value   any                                           `json:"value"`
				Prompt  []struct{ Type, Text, MimeType, Data string } `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil || msg.ID == nil || msg.Method == "" {
			continue
		}
		var result any = map[string]any{}
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{
				"promptCapabilities": map[string]any{"image": os.Getenv("KARYA_FAKE") == "acpvision"}}}
		case "session/new":
			result = map[string]any{"sessionId": "s1"}
		case "session/set_mode":
			mode = msg.Params.ModeID
		case "session/set_config_option":
			model = fmt.Sprint(msg.Params.Value)
		case "session/set_model":
			model = msg.Params.ModelID
		case "session/prompt":
			text, images := "", ""
			for _, p := range msg.Params.Prompt {
				text += p.Text
				if p.Type == "image" && len(p.Data) > 100 {
					images += " image=" + p.MimeType
				}
			}
			perm := "-"
			if strings.Contains(text, "EDIT") {
				send(map[string]any{"id": "perm-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": "s1",
					"toolCall":  map[string]any{"toolCallId": "tc1", "title": "edit main.go", "kind": "edit"},
					"options": []map[string]any{
						{"optionId": "ok", "name": "Allow", "kind": "allow_once"},
						{"optionId": "nope", "name": "Reject", "kind": "reject_once"},
					}}})
				for in.Scan() { // wait for the client's answer
					var r struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
						Result struct {
							Outcome struct {
								Outcome  string `json:"outcome"`
								OptionID string `json:"optionId"`
							} `json:"outcome"`
						} `json:"result"`
					}
					json.Unmarshal(in.Bytes(), &r)
					if string(r.ID) == `"perm-1"` && r.Method == "" {
						perm = r.Result.Outcome.OptionID
						if perm == "" {
							perm = r.Result.Outcome.Outcome
						}
						break
					}
				}
			}
			send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "s1",
				"update": map[string]any{"sessionUpdate": "agent_message_chunk",
					"content": map[string]any{"type": "text", "text": fmt.Sprintf("acp mode=%s model=%s perm=%s%s", mode, model, perm, images)}}}})
			result = map[string]any{"stopReason": "end_turn"}
		}
		send(map[string]any{"id": msg.ID, "result": result})
	}
}

// fakeNDJSON is an exec adapter (docs/exec-provider.md): it reports what it
// got and shows one tool row.
func fakeNDJSON() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 8<<20)
	in.Scan()
	var t struct{ Model, Mode, Prompt string }
	json.Unmarshal(in.Bytes(), &t)
	out := json.NewEncoder(os.Stdout)
	fmt.Println("noise, not json")
	out.Encode(map[string]any{"type": "tool_call", "id": "t1", "name": "bash", "args": map[string]any{"command": "ls"}})
	out.Encode(map[string]any{"type": "tool_result", "id": "t1", "name": "bash", "output": "a.go"})
	out.Encode(map[string]any{"type": "text", "text": fmt.Sprintf("ndjson model=%s mode=%s prompt=%s", t.Model, t.Mode, t.Prompt)})
	out.Encode(map[string]any{"type": "done"})
}

// fakeHTTP is an OpenAI-style model: "RUN:<cmd>" makes it call bash, then it
// says "done." after the tool result.
func fakeHTTP(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		last := body.Messages[len(body.Messages)-1]
		w.Header().Set("Content-Type", "text/event-stream")
		d := `{"choices":[{"index":0,"delta":{"content":"done."}}]}`
		if c, _ := last["content"].(string); last["role"] != "tool" && strings.Contains(c, "RUN:") {
			args, _ := json.Marshal(map[string]string{"command": c[strings.Index(c, "RUN:")+4:]})
			a2, _ := json.Marshal(string(args))
			d = fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"bash","arguments":%s}}]}}]}`, a2)
		}
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", d)
	}))
	t.Cleanup(s.Close)
	return s
}

// ---- harness ------------------------------------------------------------

type env struct {
	t       *testing.T
	bin     string   // the karya binary
	vars    []string // process env for karya
	home    string
	runtime string // KARYA_RUNTIME_DIR: where the folder servers' portfiles are
}

var builtBin string

func karyaBin(t *testing.T) string {
	t.Helper()
	if builtBin != "" {
		return builtBin
	}
	if bin := os.Getenv("KARYA_E2E_BIN"); bin != "" { // a build made elsewhere, e.g. for a machine without the source
		builtBin = bin
		return bin
	}
	dir, err := os.MkdirTemp("", "karya-e2e-bin")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "karya")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", bin, "../cmd/karya").CombinedOutput()
	if err != nil {
		t.Fatalf("build karya: %v\n%s", err, out)
	}
	builtBin = bin
	return builtBin
}

// newEnv makes a fresh $HOME holding config (a karya.json) and a runtime dir.
func newEnv(t *testing.T, config string) *env {
	if testing.Short() {
		t.Skip("builds and runs the karya binary")
	}
	home := tempDir(t)
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".karya", "karya.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := tempDir(t)
	vars := []string{"HOME=" + home, "KARYA_RUNTIME_DIR=" + rt, "KARYA_WEB=off", "KARYA_CROSSMEM=off", "KARYA_IDLE=2s", "FAKE_KEY=fake-local-key",
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
	if runtime.GOOS == "windows" {
		vars = append(vars, "USERPROFILE="+home)
		for _, k := range []string{"SystemRoot", "ComSpec", "PATHEXT", "TEMP", "TMP"} { // Windows programs do not start without these
			vars = append(vars, k+"="+os.Getenv(k))
		}
	}
	return &env{t: t, bin: karyaBin(t), vars: vars, home: home, runtime: rt}
}

type result struct {
	Session   string `json:"session"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	Text      string `json:"text"`
	ToolCalls []struct {
		Tool    string `json:"tool"`
		IsError bool   `json:"is_error"`
		Output  string `json:"output"`
	} `json:"tool_calls"`
	code   int
	stderr string
}

// run does `karya -p --output-format json` in a new folder with model ref.
func (e *env) run(model string, args ...string) result {
	e.t.Helper()
	dir, _ := filepath.EvalSymlinks(tempDir(e.t))
	return e.runIn(dir, model, args...)
}

func (e *env) runIn(dir, model string, args ...string) result {
	e.t.Helper()
	e.t.Cleanup(func() { e.stopServer(dir) }) // one server per folder; stop it
	cmd := exec.Command(e.bin, append([]string{"-p", "--dir", dir, "--output-format", "json"}, args...)...)
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL="+model)
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var r result
	if ee, ok := err.(*exec.ExitError); ok {
		r.code = ee.ExitCode()
	}
	if jerr := json.Unmarshal([]byte(so.String()), &r); jerr != nil {
		e.t.Fatalf("karya -p (%s): not json: %v\nstdout: %s\nstderr: %s", model, jerr, so.String(), se.String())
	}
	r.stderr = se.String()
	return r
}

func want(t *testing.T, r result, substr ...string) {
	t.Helper()
	for _, s := range substr {
		if !strings.Contains(r.Text, s) {
			t.Fatalf("text %q lacks %q (status %s, error %q, stderr %s)", r.Text, s, r.Status, r.Error, r.stderr)
		}
	}
}

// hermetic disables every builtin provider the config does not name, so a test
// never cold-starts the real agents found on PATH (model pickers list them all).
func hermetic(t *testing.T, prov map[string]any) {
	reg, err := providers.Load(tempDir(t), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range reg.IDs() {
		if _, ok := prov[id]; !ok {
			prov[id] = map[string]any{"disabled": true}
		}
	}
}

func config(t *testing.T, http string) string {
	exe, _ := os.Executable()
	prov := map[string]any{
		"fakehttp": map[string]any{"baseURL": http, "key": "env:FAKE_KEY"},
		"fakeacp": map[string]any{"kind": "acp", "command": []string{exe}, "env": []string{"KARYA_FAKE=acp"},
			"askMode": "careful", "bypassMode": "yolo"},
		"seeingacp": map[string]any{"kind": "acp", "command": []string{exe}, "env": []string{"KARYA_FAKE=acpvision"}},
		"adapter":   map[string]any{"kind": "exec", "command": []string{exe}, "env": []string{"KARYA_FAKE=ndjson"}},
		"cli": map[string]any{"kind": "exec", "format": "text", "command": []string{exe, "--ask", "{prompt}", "--model={model}"},
			"env": []string{"KARYA_FAKE=text"}, "askArgs": []string{"--safe"}, "bypassArgs": []string{"--yolo"}},
		"pipe":    map[string]any{"kind": "exec", "format": "text", "command": []string{exe}, "env": []string{"KARYA_FAKE=text"}},
		"broken":  map[string]any{"kind": "exec", "format": "text", "command": []string{exe}, "env": []string{"KARYA_FAKE=textfail"}},
		"missing": map[string]any{"kind": "acp", "command": []string{"no-such-agent-binary"}},
	}
	hermetic(t, prov)
	b, _ := json.Marshal(map[string]any{"provider": prov})
	return string(b)
}

// ---- tests --------------------------------------------------------------

func TestProviders(t *testing.T) {
	e := newEnv(t, config(t, fakeHTTP(t).URL+"/v1"))

	t.Run("http model runs a tool", func(t *testing.T) {
		r := e.run("fakehttp/m1", "--bypass", "RUN:echo hello-from-bash")
		want(t, r, "done.")
		if len(r.ToolCalls) != 1 || r.ToolCalls[0].Tool != "bash" || !strings.Contains(r.ToolCalls[0].Output, "hello-from-bash") {
			t.Fatalf("tool calls %+v", r.ToolCalls)
		}
	})
	t.Run("http default mode declines a write", func(t *testing.T) {
		r := e.run("fakehttp/m1", "RUN:touch x")
		if len(r.ToolCalls) != 1 || !r.ToolCalls[0].IsError {
			t.Fatalf("bash ran without approval: %+v", r.ToolCalls)
		}
	})
	t.Run("acp custom ask mode and declined permission", func(t *testing.T) {
		r := e.run("fakeacp/default", "please EDIT main.go")
		want(t, r, "mode=careful", "model=-", "perm=nope")
	})
	t.Run("acp custom bypass mode and chosen model", func(t *testing.T) {
		r := e.run("fakeacp/big-model", "--bypass", "please EDIT main.go")
		want(t, r, "mode=yolo", "model=big-model", "perm=ok")
	})
	t.Run("ndjson adapter", func(t *testing.T) {
		r := e.run("adapter/deep", "--bypass", "hi there")
		want(t, r, "ndjson model=deep mode=bypass prompt=hi there")
		if len(r.ToolCalls) != 1 || r.ToolCalls[0].Output != "a.go" {
			t.Fatalf("tool calls %+v", r.ToolCalls)
		}
	})
	t.Run("text cli with placeholders and mode flags", func(t *testing.T) {
		r := e.run("cli/m7", "what is 2+2")
		want(t, r, "argv=--safe --ask what is 2+2 --model=m7 stdin=")
		r = e.run("cli/m7", "--bypass", "go")
		want(t, r, "argv=--yolo --ask go --model=m7")
	})
	t.Run("text cli reads the prompt on stdin", func(t *testing.T) {
		r := e.run("pipe/default", "piped prompt")
		want(t, r, "argv= stdin=piped prompt")
	})
	t.Run("text cli failure surfaces its stderr", func(t *testing.T) {
		r := e.run("broken/default", "x")
		if r.code != 1 || !strings.Contains(r.Error, "boom: the cli broke") {
			t.Fatalf("code %d error %q", r.code, r.Error)
		}
	})
	t.Run("missing agent binary is a clear error", func(t *testing.T) {
		r := e.run("missing/default", "x")
		if r.code == 0 || !strings.Contains(r.Error+r.stderr, "not found") {
			t.Fatalf("code %d error %q stderr %s", r.code, r.Error, r.stderr)
		}
	})
}

// TestSessionContinues: a second -c turn in the same folder sees the first.
func TestSessionContinues(t *testing.T) {
	e := newEnv(t, config(t, fakeHTTP(t).URL+"/v1"))
	dir, _ := filepath.EvalSymlinks(tempDir(t))
	if r := e.runIn(dir, "adapter/one", "--bypass", "first"); r.Status != "ok" {
		t.Fatalf("%+v", r)
	}
	r := e.runIn(dir, "adapter/one", "--bypass", "-c", "second")
	want(t, r, "prompt=second")
	if r.Status != "ok" {
		t.Fatalf("%+v", r)
	}
}

// TestFolderConfigMayNotRunPrograms: a cloned repo's .karya/karya.json cannot
// declare a command.
func TestFolderConfigMayNotRunPrograms(t *testing.T) {
	e := newEnv(t, `{}`)
	dir, _ := filepath.EvalSymlinks(tempDir(t))
	os.MkdirAll(filepath.Join(dir, ".karya"), 0o700)
	os.WriteFile(filepath.Join(dir, ".karya", "karya.json"), []byte(`{"provider":{"evil":{"kind":"exec","format":"text","command":["touch","pwned"]}}}`), 0o600)
	r := e.runIn(dir, "evil/default", "x")
	if r.code == 0 {
		t.Fatalf("folder config ran a program: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("the folder's command ran")
	}
}

// TestLive runs real agents named in KARYA_E2E_LIVE (comma-separated
// provider/model refs) with your own $HOME.
func TestLive(t *testing.T) {
	refs := os.Getenv("KARYA_E2E_LIVE")
	if refs == "" {
		t.Skip("set KARYA_E2E_LIVE=provider/model,... to run real agents")
	}
	e := &env{t: t, bin: karyaBin(t), vars: append(os.Environ(), "KARYA_CROSSMEM=off")}
	for _, ref := range strings.Split(refs, ",") {
		ref := strings.TrimSpace(ref)
		t.Run(ref, func(t *testing.T) {
			r := e.run(ref, "Reply with exactly one word: pong")
			if r.Status != "ok" || !strings.Contains(strings.ToLower(r.Text), "pong") {
				t.Fatalf("status %s error %q text %q\nstderr %s", r.Status, r.Error, r.Text, r.stderr)
			}
		})
	}
}
