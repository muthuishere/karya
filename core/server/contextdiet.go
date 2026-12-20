package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
)

const (
	defaultImageAgeTurns = 8
	minDedupeOutputBytes = 256
)

// contextDiet implements deterministic, host-native context savings (#41):
//   - re-read dedupe: identical file reads in the same session return a short
//     hash-verified pointer instead of repeating the file text (cache-neutral
//     because only the new tool result is shortened; prior history is untouched).
//   - image aging: inlined image blocks older than N user turns are replaced
//     with lightweight text placeholders in BeforeLLM (copy-on-write, preserving
//     rewind and stored history).
type contextDiet struct {
	mu           sync.Mutex
	reads        map[string]map[string]readRecord // session -> key -> record
	dedupedReads int
	savedBytes   int
	agedImages   int
}

type readRecord struct {
	sha256 string
	bytes  int
}

func (e *Toolnexus) inputCompressOn() bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("KARYA_INPUT_COMPRESS"))); v != "" {
		return v == "1" || v == "on" || v == "true" || v == "yes"
	}
	e.mu.Lock()
	reg := e.reg
	e.mu.Unlock()
	return reg != nil && reg.InputCompress
}

func (e *Toolnexus) imageAgeTurns() int {
	if v := strings.TrimSpace(os.Getenv("KARYA_IMAGE_AGE_TURNS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	e.mu.Lock()
	reg := e.reg
	e.mu.Unlock()
	if reg != nil && reg.ImageAgeTurns > 0 {
		return reg.ImageAgeTurns
	}
	return defaultImageAgeTurns
}

// dedupeReadResult replaces an unchanged re-read of a file in the same session
// with a deterministic hash-verified pointer. Returns nil when not applicable.
func (d *contextDiet) dedupeReadResult(session string, ev tn.AfterToolEvent, res tn.ToolResult) *tn.ToolResult {
	if d == nil || res.IsError || len(res.Output) < minDedupeOutputBytes {
		return nil
	}
	name := strings.ToLower(strings.TrimSpace(ev.Name))
	if name != "read" && name != "read_file" {
		return nil
	}
	path, key := readDedupeKey(ev.Args)
	if key == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(res.Output))
	hash := hex.EncodeToString(sum[:8])

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reads == nil {
		d.reads = make(map[string]map[string]readRecord)
	}
	sm := d.reads[session]
	if sm == nil {
		sm = make(map[string]readRecord)
		d.reads[session] = sm
	}
	prev, seen := sm[key]
	if seen && prev.sha256 == hash {
		d.dedupedReads++
		replacement := fmt.Sprintf("[context-diet: unchanged re-read of %s (sha256:%s, %d bytes) — identical to earlier read in this session; see prior tool result]", path, hash, len(res.Output))
		if saved := len(res.Output) - len(replacement); saved > 0 {
			d.savedBytes += saved
		}
		out := res
		out.Output = replacement
		return &out
	}
	sm[key] = readRecord{sha256: hash, bytes: len(res.Output)}
	return nil
}

func (d *contextDiet) clearSession(session string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	delete(d.reads, session)
	d.mu.Unlock()
}

func readDedupeKey(m map[string]any) (displayPath, key string) {
	if len(m) == 0 {
		return "", ""
	}
	var p string
	for _, k := range []string{"file_path", "path"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			p = filepath.Clean(strings.TrimSpace(s))
			break
		}
	}
	if p == "" {
		return "", ""
	}
	offset := fmt.Sprint(m["offset"])
	limit := fmt.Sprint(m["limit"])
	return p, p + "|" + offset + "|" + limit
}

// ageOldImages replaces inlined image blocks in messages older than keepLastTurns
// user turns with lightweight text placeholders. Copy-on-write: never mutates
// the input slice or maps.
func ageOldImages(msgs []any, keepLastTurns int) ([]any, int) {
	if keepLastTurns <= 0 || len(msgs) == 0 {
		return msgs, 0
	}
	// Find the index where the recent window (last keepLastTurns user messages) begins.
	cutoff := -1
	userTurns := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := m["role"].(string); role == "user" {
			userTurns++
			if userTurns > keepLastTurns {
				cutoff = i
				break
			}
		}
	}
	if cutoff < 0 {
		return msgs, 0
	}

	var out []any
	aged := 0
	for i := 0; i <= cutoff; i++ {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := m["content"].([]any)
		if !ok || len(blocks) == 0 {
			continue
		}
		var newBlocks []any
		changed := false
		for j, b := range blocks {
			bm, ok := b.(map[string]any)
			if !ok {
				if changed {
					newBlocks = append(newBlocks, b)
				}
				continue
			}
			bt, _ := bm["type"].(string)
			if bt == "image" || bt == "image_url" {
				if !changed {
					newBlocks = make([]any, 0, len(blocks))
					newBlocks = append(newBlocks, blocks[:j]...)
					changed = true
				}
				newBlocks = append(newBlocks, map[string]any{
					"type": "text",
					"text": fmt.Sprintf("[context-diet: image aged out after >%d turns; original path remains in transcript]", keepLastTurns),
				})
				aged++
				continue
			}
			if changed {
				newBlocks = append(newBlocks, b)
			}
		}
		if changed {
			if out == nil {
				out = append([]any(nil), msgs...)
			}
			cp := make(map[string]any, len(m))
			for k, v := range m {
				cp[k] = v
			}
			cp["content"] = newBlocks
			out[i] = cp
		}
	}
	if out == nil {
		return msgs, 0
	}
	return out, aged
}
