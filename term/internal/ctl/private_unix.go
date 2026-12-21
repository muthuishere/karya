//go:build !windows

package ctl

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// privateDir makes dir a folder only this user can enter, or fails.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	return os.Chmod(dir, 0o700)
}

// shortDir is a private folder with a short path. /tmp is shared, so a
// folder somebody else put there (or a symlink) is refused.
func shortDir(id string) (string, error) {
	dir := filepath.Join("/tmp", "karya-"+strconv.Itoa(os.Getuid())+"-"+id)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	return dir, privateDir(dir)
}
