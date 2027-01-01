package importer

import (
	"os"
	"testing"

	"github.com/muthuishere/karya/core/testhome"
)

func TestMain(m *testing.M) {
	done := testhome.Isolate()
	rc := m.Run()
	done()
	os.Exit(rc)
}
