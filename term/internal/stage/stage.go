// Package stage puts files into the working folder at startup:
// `karya --file <file_id>:<relative_path>` (repeatable, at most MaxFiles).
//
// Bytes come from a Fetcher. Karya has no hosted file store yet, so the one
// implementation is a local store: a directory (KARYA_FILESTORE, else
// ~/.karya/files) holding one file per id. A remote store plugs in behind
// the same interface (it would carry its own per-file credentials).
//
// Safety:
//   - the path must be relative, stay inside the folder, and pass through no
//     symlinked directory;
//   - bytes go to a private temp file beside the target first (".karya-stage-*"),
//     synced, then linked into place; an existing file is never overwritten:
//     the next free numbered name is used instead ("report-1.pdf");
//   - before linking, the temp file must still be the same file (same
//     inode/file id and size) it was when written;
//   - temp files older than StaleAfter left by a crashed run are swept from
//     the target directories.
package stage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MaxFiles caps --file pairs per launch.
const MaxFiles = 20

// MaxBytes caps one file.
const MaxBytes = 512 << 20

// StaleAfter: temp stage files older than this are swept.
const StaleAfter = time.Hour

const tempPrefix = ".karya-stage-"

// Fetcher returns a file's bytes by id.
type Fetcher interface {
	Fetch(ctx context.Context, id string) (io.ReadCloser, error)
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// LocalStore is a directory with one file per id.
type LocalStore struct{ Dir string }

// DefaultStore is $KARYA_FILESTORE, else ~/.karya/files.
func DefaultStore() LocalStore {
	if d := os.Getenv("KARYA_FILESTORE"); d != "" {
		return LocalStore{Dir: d}
	}
	h, _ := os.UserHomeDir()
	return LocalStore{Dir: filepath.Join(h, ".karya", "files")}
}

func (s LocalStore) Fetch(_ context.Context, id string) (io.ReadCloser, error) {
	if !idRe.MatchString(id) || strings.Contains(id, "..") {
		return nil, fmt.Errorf("bad file id %q", id)
	}
	f, err := os.Open(filepath.Join(s.Dir, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("file %s: not in %s", id, s.Dir)
	}
	return f, err
}

// Spec is one parsed --file pair.
type Spec struct{ ID, Path string }

// Parse splits "file_id:relative_path" pairs and checks the count.
func Parse(pairs []string) ([]Spec, error) {
	if len(pairs) > MaxFiles {
		return nil, fmt.Errorf("--file: %d files, at most %d", len(pairs), MaxFiles)
	}
	out := make([]Spec, 0, len(pairs))
	for _, p := range pairs {
		id, rel, ok := strings.Cut(p, ":")
		if !ok || id == "" || rel == "" {
			return nil, fmt.Errorf("--file %q: want file_id:relative_path", p)
		}
		if !idRe.MatchString(id) || strings.Contains(id, "..") {
			return nil, fmt.Errorf("--file %q: bad file id", p)
		}
		out = append(out, Spec{ID: id, Path: rel})
	}
	return out, nil
}

// Result is one staged file: where it landed (relative), and whether a
// numbered name was used because the path was taken.
type Result struct {
	Spec
	Saved   string
	Renamed bool
	Err     error
}

// Stage fetches every spec into root. Each file succeeds or fails alone.
func Stage(ctx context.Context, root string, specs []Spec, f Fetcher) []Result {
	out := make([]Result, 0, len(specs))
	swept := map[string]bool{}
	for _, s := range specs {
		r := Result{Spec: s}
		target, err := safeTarget(root, s.Path)
		if err == nil {
			dir := filepath.Dir(target)
			if err = os.MkdirAll(dir, 0o755); err == nil {
				if _, err = safeTarget(root, s.Path); err == nil { // MkdirAll followed no symlink
					if !swept[dir] {
						sweep(dir, time.Now())
						swept[dir] = true
					}
					var saved string
					saved, err = stageOne(ctx, f, s.ID, target)
					if err == nil {
						rel, _ := filepath.Rel(root, saved)
						r.Saved, r.Renamed = filepath.ToSlash(rel), saved != target
					}
				}
			}
		}
		r.Err = err
		out = append(out, r)
	}
	return out
}

// safeTarget resolves rel under root, refusing absolute, drive, UNC and
// escaping paths and any symlink on the way.
func safeTarget(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("%q: path must be relative to the folder", rel)
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
		if part == ".." {
			return "", fmt.Errorf("%q: path leaves the folder", rel)
		}
	}
	if clean == "." || strings.HasPrefix(filepath.Base(clean), tempPrefix) {
		return "", fmt.Errorf("%q: not a file name", rel)
	}
	cur := root
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%q: goes through a symlink (%s)", rel, cur)
		}
		if i < len(parts)-1 && !st.IsDir() {
			return "", fmt.Errorf("%q: %s is not a directory", rel, cur)
		}
	}
	return filepath.Join(root, clean), nil
}

func stageOne(ctx context.Context, f Fetcher, id, target string) (string, error) {
	rc, err := f.Fetch(ctx, id)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	var rb [8]byte
	rand.Read(rb[:])
	tmp := filepath.Join(filepath.Dir(target), tempPrefix+hex.EncodeToString(rb[:]))
	tf, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp) // after a link it is only a second name
	n, err := io.Copy(tf, io.LimitReader(rc, MaxBytes+1))
	if err == nil && n > MaxBytes {
		err = fmt.Errorf("file %s: larger than %d MiB", id, MaxBytes>>20)
	}
	if err == nil {
		err = tf.Sync()
	}
	if cerr := tf.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	os.Chmod(tmp, 0o644) // private while written; a normal file once placed
	written, err := os.Lstat(tmp)
	if err != nil {
		return "", err
	}
	for i := 0; i < 1000; i++ {
		cand := numbered(target, i)
		now, err := os.Lstat(tmp)
		if err != nil || !os.SameFile(written, now) || now.Size() != n || !now.Mode().IsRegular() {
			return "", fmt.Errorf("file %s: the staged copy changed before it was placed", id)
		}
		err = os.Link(tmp, cand) // fails if cand exists: never overwrites
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil { // no hard links here: exclusive create + copy
			err = copyExclusive(tmp, cand)
			if errors.Is(err, os.ErrExist) {
				continue
			}
			if err != nil {
				return "", err
			}
		}
		return cand, nil
	}
	return "", fmt.Errorf("file %s: no free name for %s", id, target)
}

// numbered is target, then "name-1.ext", "name-2.ext", ...
func numbered(target string, i int) string {
	if i == 0 {
		return target
	}
	ext := filepath.Ext(target)
	if ext == filepath.Base(target) { // a dotfile: ".env" -> ".env-1", not "-1.env"
		ext = ""
	}
	return fmt.Sprintf("%s-%d%s", strings.TrimSuffix(target, ext), i, ext)
}

func copyExclusive(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// sweep removes this package's temp files older than StaleAfter from dir.
func sweep(dir string, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), tempPrefix) || !e.Type().IsRegular() {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > StaleAfter {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
