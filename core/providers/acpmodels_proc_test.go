//go:build !windows

package providers

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Listing an ACP agent's models must not leave its children running. Agents
// are often launchers (copilot starts its real binary); a child that outlives
// the listing goes on writing into HOME.
func TestACPModelListingKillsTheAgentsChildren(t *testing.T) {
	r, err := Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(t.TempDir(), "late-write")
	launcher := filepath.Join(t.TempDir(), "agent.sh")
	script := "#!/bin/sh\n(sleep 1; touch \"" + mark + "\") </dev/null >/dev/null 2>&1 &\nexit 0\n"
	if err := os.WriteFile(launcher, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	p := *r.P["copilot"]
	p.Command = []string{launcher}
	r.Models(context.Background(), &p, nil, t.TempDir(), true) // the agent dies at once; listing fails
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the agent's child outlived the model listing and wrote its file")
	}
}
