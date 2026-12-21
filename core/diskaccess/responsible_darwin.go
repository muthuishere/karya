package diskaccess

import (
	"bytes"
	"runtime"
	"syscall"
	"unsafe"
)

// responsiblePath is the program macOS holds responsible for pid, or "" when
// it can't be told. It asks a libSystem function that is not in the public
// headers, so it is looked up at run time: a macOS without it gives "", not a
// binary that fails to start. No cgo: release builds have it off.
//
// The path is the part to trust. Once the responsible app has quit, the pid
// this function returns falls back to pid itself, while macOS goes on
// charging the app at the path.
func responsiblePath(pid int) string {
	name := []byte("responsibility_get_responsible_for_pid\x00")
	const rtldDefault = ^uintptr(1) // (void *)-2
	fn, _, _ := syscall6(dlsymTrampolineAddr, rtldDefault, uintptr(unsafe.Pointer(&name[0])), 0, 0, 0, 0)
	runtime.KeepAlive(name)
	if fn == 0 {
		return ""
	}
	var rpid int32
	var uid uint64
	buf := make([]byte, 4096)
	size := uint64(len(buf))
	r, _, _ := syscall6(fn, uintptr(pid), uintptr(unsafe.Pointer(&rpid)), uintptr(unsafe.Pointer(&uid)),
		uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&buf[0])), 0)
	runtime.KeepAlive(buf)
	if int32(r) != 0 {
		return ""
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf)
}

// The same way golang.org/x/sys/unix calls libSystem.

//go:cgo_import_dynamic libc_dlsym dlsym "/usr/lib/libSystem.B.dylib"

var dlsymTrampolineAddr uintptr

//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)
