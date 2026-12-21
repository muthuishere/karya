package ctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// File modes do not protect files on Windows; the folder's access list does.
// The socket inherits it, and Windows checks it when a process connects.

// ownerOnly is an access list with one entry, full control for this user,
// that takes nothing from the parent folder.
func ownerOnly() (user *windows.SID, sd *windows.SECURITY_DESCRIPTOR, err error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, err
	}
	sd, err = windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + u.User.Sid.String() + ")")
	return u.User.Sid, sd, err
}

// privateDir makes dir a folder only this user can enter, or fails.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	user, sd, err := ownerOnly()
	if err != nil {
		return err
	}
	// An owner can change the list again, so it must be us. An elevated
	// process creates folders that belong to Administrators.
	have, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := have.Owner()
	if err != nil {
		return err
	}
	if !owner.Equals(user) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && !owner.IsWellKnown(windows.WinLocalSystemSid) {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("%s cannot be made private: %w", dir, err)
	}
	return nil
}

// shortDir is a private folder with a short path, in ProgramData: the user's
// own folders are the ones whose path is too long. It is created private, and
// a folder somebody else put there (or a link) is refused.
func shortDir(id string) (string, error) {
	base := os.Getenv("ProgramData")
	if base == "" {
		return "", errors.New("ProgramData is not set")
	}
	_, sd, err := ownerOnly()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "karya-"+id)
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(path, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	return dir, privateDir(dir)
}
