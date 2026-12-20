//go:build !windows

package e2e

import (
	"encoding/json"
	"sync"
	"testing"
)

// `karya --model fake/m2` opens the UI on that model: the prompt typed there
// goes to m2, not to the folder's default.
func TestTUIModelFlagSwitchesTheModel(t *testing.T) {
	var mu sync.Mutex
	var models []string
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		var body struct{ Model string }
		json.Unmarshal(c.Raw, &body)
		mu.Lock()
		models = append(models, body.Model)
		mu.Unlock()
		return reply{text: "done."}
	})
	r := startTUIArgs(t, configJSON(map[string]*fakeAPI{"fake": api}, nil), "fake/m1", "modelflag", " --model fake/m2")
	r.must("send", "hello there")
	r.must("wait", "idle", "--timeout", "30s")
	mu.Lock()
	defer mu.Unlock()
	if len(models) == 0 || models[len(models)-1] != "m2" {
		t.Fatalf("--model fake/m2: the prompt went to %v", models)
	}
}
