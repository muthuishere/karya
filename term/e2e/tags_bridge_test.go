//go:build tnbridge

package e2e

// The binary under test is built with the bridge, and a freehand session
// offers bash alone: other tools are reached from bash through tn-tool.
var (
	buildTags       = []string{"-tags", "tnbridge"}
	freehandOffered = []string{"bash"}
	freehandHidden  = []string{"history", "edit", "write", "call_tool", "REPL", "task", "thread_spawn", "skill"}
	knownBloat      = map[string]string{}
)
