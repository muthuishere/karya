package server

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/muthuishere/karya/core/osfile"
)

// toolUsage counts tool calls per folder (.karya/tool-usage.json). Tool
// tiers read it when a session's plan is built: the most used tools stay
// loaded under budget pressure.
type toolUsage struct {
	mu    sync.Mutex
	path  string
	n     map[string]int
	dirty int
}

func openUsage(root string) *toolUsage {
	u := &toolUsage{path: filepath.Join(root, ".karya", "tool-usage.json"), n: map[string]int{}}
	if b, err := os.ReadFile(u.path); err == nil {
		json.Unmarshal(b, &u.n)
	}
	return u
}

func (u *toolUsage) get(name string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.n[name]
}

// inc counts one call; the file is written every 10 calls and on close.
func (u *toolUsage) inc(name string) {
	u.mu.Lock()
	u.n[name]++
	u.dirty++
	flush := u.dirty >= 10
	u.mu.Unlock()
	if flush {
		u.save()
	}
}

func (u *toolUsage) save() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.dirty == 0 {
		return
	}
	b, _ := json.Marshal(u.n)
	if err := os.MkdirAll(filepath.Dir(u.path), 0o700); err != nil {
		log.Printf("karyad: tool usage: %v", err)
		return
	}
	tmp := u.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		err = osfile.Rename(tmp, u.path)
		if err == nil {
			u.dirty = 0
			return
		}
	}
	log.Printf("karyad: tool usage: could not save %s", u.path)
}
