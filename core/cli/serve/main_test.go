package serve

import (
	"os"
	"testing"

	"github.com/muthuishere/karya/core/testhome"
)

// TestMain gives the servers these tests start a temporary HOME: a server
// writes the usage ledger and, through crossmem, installs skills there.
func TestMain(m *testing.M) {
	os.Setenv("KARYA_CROSSMEM", "off") // tests must not run the user's crossmem
	done := testhome.Isolate()
	rc := m.Run()
	done()
	os.Exit(rc)
}
