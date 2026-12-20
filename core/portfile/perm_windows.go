//go:build windows

package portfile

import "os"

// checkOwner relies on the per-user profile ACL of os.UserCacheDir on Windows.
func checkOwner(os.FileInfo) error { return nil }
