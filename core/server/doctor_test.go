package server

import (
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/wire"
)

// TestDoctorQueryBeforeEngine: the answer comes while the engine is still
// starting, and is about the server process.
func TestDoctorQueryBeforeEngine(t *testing.T) {
	Version = "9.9.9"
	t.Cleanup(func() { Version = "" })
	srv := New("tok", nil)
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Shutdown(time.Second) })
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(5 * time.Second))
	if err := wire.NewEncoder(nc).Encode(wire.Frame{V: wire.Version, Kind: wire.KindQuery, Query: "doctor", Seq: 1, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	f, err := wire.NewDecoder(nc).Decode()
	if err != nil || f.Kind != wire.KindResult || f.IsError {
		t.Fatalf("got %+v %v", f, err)
	}
	var r DoctorReport
	if err := json.Unmarshal([]byte(f.Output), &r); err != nil {
		t.Fatalf("%v: %s", err, f.Output)
	}
	if r.Version != "9.9.9" || r.PID != os.Getpid() || r.Exe == "" || r.Disk.Status == "" {
		t.Fatalf("got %+v", r)
	}
}
