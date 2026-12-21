//go:build !darwin

package diskaccess

// Check reports NotApplicable: only macOS has Full Disk Access.
func Check() Result { return Result{Status: NotApplicable} }

// SurvivesUpdate is only meaningful on macOS.
func SurvivesUpdate(string) (survives, known bool) { return false, false }
