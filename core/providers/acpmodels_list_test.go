package providers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary is the fake agent: it lists the models named in the
// variable, as an ACP "model" config option.
func init() {
	list := os.Getenv("KARYA_FAKE_ACP_MODELS")
	if list == "" {
		return
	}
	var opts []map[string]string
	for _, m := range strings.Split(list, ",") {
		id, name, _ := strings.Cut(m, "=")
		opts = append(opts, map[string]string{"value": id, "name": name})
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage
			Method string
		}
		json.Unmarshal(in.Bytes(), &msg)
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"sessionId": "s",
			"configOptions": []map[string]any{{"id": "model", "options": opts}}}})
		fmt.Println(string(b))
	}
	os.Exit(0)
}

// The agent's models keep its order and its names, and a cached list is not
// used for another command: an update of the adapter shows at once.
func TestACPModelsKeepNamesAndFollowTheCommand(t *testing.T) {
	r, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	list := func(models string, extra ...string) []Listed {
		t.Helper()
		p := &Provider{ID: "a", Kind: KindACP, Command: append([]string{os.Args[0]}, extra...), Default: "default", Env: []string{"KARYA_FAKE_ACP_MODELS=" + models}}
		ms, err := r.Models(context.Background(), p, nil, cache, false)
		if err != nil {
			t.Fatal(err)
		}
		return ms
	}
	got := list("default=Default,zeta=Zeta 2,alpha=Alpha 1")
	if len(got) != 3 || got[0].ID != "default" || got[1] != (Listed{ID: "zeta", Name: "Zeta 2"}) || got[2].ID != "alpha" {
		t.Fatalf("models = %+v", got)
	}
	if got = list("new=New"); len(got) != 3 {
		t.Fatalf("the same command must use the cache: %+v", got)
	}
	if got = list("new=New", "--v2"); len(got) != 2 || got[1].ID != "new" {
		t.Fatalf("another command used the old list: %+v", got)
	}
}

// The adapters were renamed. The old packages still run, with old models: an
// installed one is used only when there is nothing else.
func TestRenamedAdaptersAreNotUsed(t *testing.T) {
	r, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"claude", "codex"} {
		for _, c := range r.P[id].Alt {
			if strings.Contains(strings.Join(c, " "), "@zed-industries/") {
				t.Errorf("%s runs the renamed package: %v", id, c)
			}
		}
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "node_modules", "@zed-industries", "codex-acp", "bin", "codex-acp.js")
	os.MkdirAll(filepath.Dir(real), 0o700)
	os.WriteFile(real, []byte("#!/bin/sh\n"), 0o700)
	link := filepath.Join(dir, "codex-acp")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	have := map[string]string{"codex-acp": link, "npx": "/bin/npx"}
	r.LookPath = func(n string) (string, error) {
		if p := have[n]; p != "" {
			return p, nil
		}
		return "", errors.New("no")
	}
	if a, err := r.Argv(r.P["codex"]); err != nil || a[0] != "/bin/npx" {
		t.Fatalf("argv = %v %v", a, err)
	}
	delete(have, "npx")
	if a, err := r.Argv(r.P["codex"]); err != nil || a[0] != link {
		t.Fatalf("without npx: %v %v", a, err)
	}
}
