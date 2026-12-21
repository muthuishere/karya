// Package osfile is os.Rename, os.Remove and os.ReadFile for files that other
// Karya processes use at the same time.
//
// Windows refuses to replace, remove or open a file while another process has
// it open or is replacing it: a client reading a port file, a second UI, a
// virus scanner. Such a hold lasts about a millisecond, so these functions
// repeat a refused call for up to half a second. On other systems they are the
// plain calls.
package osfile

import (
	"os"
	"time"
)

// Wait is how long a refused call is repeated.
const Wait = 500 * time.Millisecond

func Rename(from, to string) error {
	return Retry(func() error { return os.Rename(from, to) })
}

func Remove(path string) error {
	return Retry(func() error { return os.Remove(path) })
}

func ReadFile(path string) (b []byte, err error) {
	err = Retry(func() error { b, err = os.ReadFile(path); return err })
	return b, err
}

// Retry repeats op while Windows refuses it because the file is in use. Any
// other error is returned at once.
func Retry(op func() error) error {
	err := op()
	if err == nil || !inUse(err) {
		return err
	}
	for end := time.Now().Add(Wait); err != nil && inUse(err) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
		err = op()
	}
	return err
}
