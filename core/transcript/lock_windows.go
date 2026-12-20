//go:build windows

package transcript

import (
	"errors"
	"os"
	"syscall"
)

// lockFile opens path with no sharing allowed: while this handle is open,
// any other open of the file fails with a sharing violation.
func lockFile(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errSharingViolation) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// errSharingViolation is ERROR_SHARING_VIOLATION (32), which package syscall
// does not name.
const errSharingViolation = syscall.Errno(32)
