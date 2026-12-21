// Package diskaccess answers one question: can this process read files that
// macOS keeps behind Full Disk Access, and if not, which app needs it?
//
// macOS does not judge a command-line program by its own name. It judges the
// app that started it (the "responsible" app): the terminal for a UI, and for
// the folder's background server, whichever app started that server first.
// The server keeps that app for its whole life, also after the app quits.
//
// On other systems there is nothing to check and Check says NotApplicable.
package diskaccess

import (
	"strings"
)

// Status is the outcome of a check.
type Status string

const (
	Granted       Status = "granted"
	Denied        Status = "denied"
	Unknown       Status = "unknown"        // could not tell; Detail says why
	NotApplicable Status = "not_applicable" // not macOS
)

// Result is what one process found out about itself.
type Result struct {
	Status Status `json:"status"`
	// App is what macOS charges this process's file access to: the .app
	// bundle, or the program when it is not in one. Empty when unknown.
	App    string `json:"app,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// SettingsURL opens System Settings at Privacy & Security, Full Disk Access.
const SettingsURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"

// Bundle is the outermost .app holding path, or path itself.
func Bundle(path string) string {
	if i := strings.Index(path, ".app/"); i >= 0 {
		return path[:i+len(".app")]
	}
	return path
}
