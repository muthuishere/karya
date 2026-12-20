//go:build !windows

package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

// A skill inside an extension folder is found by the real binary: the model
// loads it with the skill tool and gets its body.
func TestExtensionSkillIsFoundAndLoaded(t *testing.T) {
	api := newFakeAPI(t, "openai", func(c apiCall) reply {
		_, at := userTurn(c)
		done := resultsSince(c, at)
		if len(done) == 0 {
			return reply{calls: []toolCall{{"skill", map[string]any{"name": "deploy-steps"}}}}
		}
		return reply{text: "skill said: " + done[len(done)-1].text}
	})
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	dir := folder(t)
	writeFile(t, filepath.Join(dir, ".karya", "extensions", "ops", "skills", "deploy-steps", "SKILL.md"),
		"---\nname: deploy-steps\ndescription: how to deploy\n---\nEXT-SKILL-BODY-42: build, then ship.\n")

	r := e.runJSON(dir, "fake/m1", nil, "--bypass", "load the deploy skill")
	mustOK(t, r)
	if !strings.Contains(r.Text, "EXT-SKILL-BODY-42") {
		t.Fatalf("the extension skill was not loaded: %q", r.Text)
	}
}
