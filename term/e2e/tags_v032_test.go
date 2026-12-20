//go:build !tnbridge

package e2e

// The binary under test is built with these flags, and a freehand session
// on ToolNexus v0.32.0 offers bash and history.
var (
	buildTags       []string
	freehandOffered = []string{"bash", "history"}
	freehandHidden  = []string{"edit", "write", "call_tool", "REPL", "task", "thread_spawn", "skill"}
	// v0.32.0 freehand sends every MCP tool schema; the tn-tool bridge
	// (-tags tnbridge) sends none. Drop this with the ToolNexus bump.
	knownBloat = map[string]string{"freehand": "freehand-mcp-schemas-until-toolnexus-bump"}
)
