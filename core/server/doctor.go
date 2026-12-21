package server

import (
	"context"
	"encoding/json"
	"os"

	"github.com/muthuishere/karya/core/diskaccess"
)

// Version is the build serving this folder; the karya binary sets it.
var Version string

// DoctorReport is the "doctor" query's answer: what only the server itself
// can say. macOS may judge its file access differently from the client's.
type DoctorReport struct {
	Version string            `json:"version,omitempty"`
	PID     int               `json:"pid"`
	Exe     string            `json:"exe,omitempty"`
	Disk    diskaccess.Result `json:"disk"`
}

func init() { queries["doctor"] = queryDoctor }

// queryDoctor never waits for the engine: a server that cannot start one is
// when the question gets asked.
func queryDoctor(*Server, context.Context, string, string) (string, error) {
	exe, _ := os.Executable()
	b, err := json.Marshal(DoctorReport{Version: Version, PID: os.Getpid(), Exe: exe, Disk: diskaccess.Check()})
	return string(b), err
}
