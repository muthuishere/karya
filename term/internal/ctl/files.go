package ctl

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/muthuishere/karya/core/osfile"
)

// listenIn opens the socket name in dir, which must be private already. A
// socket path has a limit of about 100 bytes; when the home folder's path is
// too long, the socket goes to a private folder with a short path instead
// (the entry says where).
func listenIn(dir, name string) (net.Listener, string, error) {
	sock := filepath.Join(dir, name)
	osfile.Remove(sock) // a leftover from a crashed process with our pid
	ln, err := net.Listen("unix", sock)
	if err == nil || !errors.Is(err, syscall.EINVAL) {
		return ln, sock, err
	}
	sum := sha256.Sum256([]byte(dir))
	short, serr := shortDir(hex.EncodeToString(sum[:6]))
	if serr != nil {
		return nil, "", errors.Join(err, serr)
	}
	sock = filepath.Join(short, name)
	osfile.Remove(sock)
	ln, err = net.Listen("unix", sock)
	return ln, sock, err
}

// sweep removes sockets of UIs that crashed before they were listed. The
// ones that were listed are cleaned by List.
func sweep(dir string) {
	socks, _ := filepath.Glob(filepath.Join(dir, "ui-*.sock"))
	for _, f := range socks {
		base := strings.TrimSuffix(f, ".sock")
		if _, err := os.Stat(base + ".json"); err == nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(base), "ui-"))
		if err != nil || alive(pid) {
			continue
		}
		if c, err := Dial(f); err == nil { // a process this one cannot see, e.g. outside its container
			c.Close()
			continue
		}
		os.Remove(f)
	}
}
