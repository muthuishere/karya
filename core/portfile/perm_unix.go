//go:build !windows

package portfile

import (
	"fmt"
	"os"
	"syscall"
)

func checkOwner(st os.FileInfo) error {
	if m := st.Mode().Perm(); m&0o077 != 0 {
		return fmt.Errorf("mode %o is group/other accessible", m)
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Getuid() {
		return fmt.Errorf("owned by uid %d, not %d", s.Uid, os.Getuid())
	}
	return nil
}
