package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoundTripAllKinds(t *testing.T) {
	frames := []Frame{
		{Kind: KindSubmit, Prompt: "hi\nthere \"q\" <b>", Continue: true, Seq: 1},
		{Kind: KindAnswer, Session: "s1", Turn: 2, ID: "ask-1", Answer: "yes", Seq: 2},
		{Kind: KindCancel, Session: "s1", Turn: 2, Seq: 3},
		{Kind: KindText, Session: "s1", Turn: 1, Seq: 1, Text: "héllo ✓ \u2028"},
		{Kind: KindToolCall, Session: "s1", Turn: 1, Seq: 2, ID: "c1", Tool: "bash", Args: json.RawMessage(`{"cmd":"ls"}`)},
		{Kind: KindToolResult, Session: "s1", Turn: 1, Seq: 3, ID: "c1", Tool: "edit", Output: "ok", Patch: "--- a\n+++ b\n", IsError: true},
		{Kind: KindAsk, Session: "s1", Turn: 1, Seq: 4, ID: "ask-1", Question: "run?", Options: []string{"yes", "no"}},
		{Kind: KindTodo, Session: "s1", Turn: 1, Seq: 5, Todos: []Todo{{Text: "a", Status: "done"}}},
		{Kind: KindUsage, Session: "s1", Turn: 1, Seq: 6, Usage: &Usage{InputTokens: 10, OutputTokens: 3, Model: "m"}},
		{Kind: KindCompacted, Session: "s1", Turn: 1, Seq: 7, Summary: "sum", TokensBefore: 100, TokensAfter: 10},
		{Kind: KindDone, Session: "s1", Turn: 1, Seq: 8, Status: StatusOK},
		{Kind: KindDone, Session: "s1", Seq: 9, Turn: 4, Status: StatusRejected, ReplyTo: 2, Error: ReasonBusy},
	}
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	for _, f := range frames {
		if err := enc.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	if n := bytes.Count(buf.Bytes(), []byte("\n")); n != len(frames) {
		t.Fatalf("newlines = %d, want %d (embedded newline leaked)", n, len(frames))
	}
	dec := NewDecoder(&buf)
	for i, want := range frames {
		got, err := dec.Decode()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		want.V = Version
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		if !bytes.Equal(a, b) {
			t.Fatalf("frame %d:\n got %s\nwant %s", i, b, a)
		}
	}
	if _, err := dec.Decode(); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestThreadIDRoundTrip(t *testing.T) {
	// Omitted when empty (backwards-compatible with single-thread clients).
	plain, err := Marshal(Frame{Kind: KindText, Session: "s1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "thread_id") {
		t.Fatalf("empty ThreadID was not omitted: %s", plain)
	}

	// Preserved when set.
	raw, err := Marshal(Frame{Kind: KindToolCall, Session: "s1", ThreadID: "thr-1", Turn: 2, ID: "c1", Tool: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"thread_id":"thr-1"`) {
		t.Fatalf("missing thread_id in encoded frame: %s", raw)
	}
	got, err := NewDecoder(bytes.NewReader(raw)).Decode()
	if err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != "thr-1" {
		t.Fatalf("decoded ThreadID = %q, want thr-1", got.ThreadID)
	}
}

func TestKindDirection(t *testing.T) {
	for _, k := range []Kind{KindText, KindToolCall, KindToolResult, KindAsk, KindTodo, KindUsage, KindDone, KindCompacted} {
		if !k.FromServer() || k.FromClient() {
			t.Errorf("%s direction wrong", k)
		}
	}
	for _, k := range []Kind{KindSubmit, KindAnswer, KindCancel} {
		if k.FromServer() || !k.FromClient() {
			t.Errorf("%s direction wrong", k)
		}
	}
	// The plan of record lists the kinds "and nothing else".
	if Kind("error").FromServer() || Kind("error").FromClient() {
		t.Error("error is not a wire kind")
	}
}

func TestOneMiBRoundTrip(t *testing.T) {
	// Worst-ish case: control bytes escape to \u00XX (6x).
	payload := strings.Repeat("a\x01\"\n\\é", (1<<20)/7)
	var buf bytes.Buffer
	if err := NewEncoder(&buf).Encode(Frame{Kind: KindToolResult, ID: "c", Output: payload}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= 1<<20 {
		t.Fatalf("expected escaped frame > 1 MiB, got %d", buf.Len())
	}
	f, err := NewDecoder(&buf).Decode()
	if err != nil {
		t.Fatal(err)
	}
	if f.Output != payload {
		t.Fatal("payload mismatch")
	}
}

func TestOneMiBOverTCPPartialReads(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	payload := strings.Repeat("x", 1<<20)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		w := NewWriter(c, 16)
		for i := 0; i < 5; i++ {
			w.Send(Frame{Kind: KindToolResult, Seq: uint64(i + 1), Output: payload})
		}
		w.Close()
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	d := NewDecoder(c)
	for i := 0; i < 5; i++ {
		f, err := d.Decode()
		if err != nil {
			t.Fatal(err)
		}
		if f.Seq != uint64(i+1) || len(f.Output) != 1<<20 {
			t.Fatalf("frame %d bad: seq=%d len=%d", i, f.Seq, len(f.Output))
		}
	}
}

// trickleReader returns one byte per Read, forcing every partial-read path.
type trickleReader struct{ r io.Reader }

func (t trickleReader) Read(p []byte) (int, error) { return t.r.Read(p[:1]) }

func TestTrickleRead(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.Encode(Frame{Kind: KindText, Text: "one"})
	enc.Encode(Frame{Kind: KindText, Text: strings.Repeat("z", 200000)})
	d := NewDecoder(trickleReader{&buf})
	f, err := d.Decode()
	if err != nil || f.Text != "one" {
		t.Fatal(f, err)
	}
	f, err = d.Decode()
	if err != nil || len(f.Text) != 200000 {
		t.Fatal(err)
	}
}

// shortWriter accepts at most 3 bytes per Write.
type shortWriter struct{ bytes.Buffer }

func (s *shortWriter) Write(p []byte) (int, error) {
	if len(p) > 3 {
		p = p[:3]
	}
	return s.Buffer.Write(p)
}

func TestShortWrites(t *testing.T) {
	var sw shortWriter
	if err := NewEncoder(&sw).Encode(Frame{Kind: KindText, Text: "hello world"}); err != nil {
		t.Fatal(err)
	}
	f, err := NewDecoder(&sw.Buffer).Decode()
	if err != nil || f.Text != "hello world" {
		t.Fatal(f, err)
	}
}

func TestOversizeDoesNotDesync(t *testing.T) {
	in := `{"v":1,"kind":"text","text":"` + strings.Repeat("x", 500) + `"}` + "\n" +
		`{"v":1,"kind":"text","text":"after"}` + "\n"
	d := NewDecoderSize(strings.NewReader(in), 100)
	_, err := d.Decode()
	if !errors.Is(err, ErrFrameTooLarge) || !Recoverable(err) {
		t.Fatalf("want recoverable too-large, got %v", err)
	}
	f, err := d.Decode()
	if err != nil || f.Text != "after" {
		t.Fatalf("desync: %v %v", f, err)
	}
}

func TestMalformedAndVersionRecover(t *testing.T) {
	in := "not json\n" +
		`{"v":1}` + "\n" +
		`{"v":2,"kind":"text","text":"future"}` + "\n" +
		"\r\n\n" +
		`{"v":1,"kind":"done","status":"ok"}` + "\r\n"
	d := NewDecoder(strings.NewReader(in))
	codes := []string{CodeMalformed, CodeMalformed, CodeVersion}
	for _, c := range codes {
		_, err := d.Decode()
		var fe *FrameError
		if !errors.As(err, &fe) || fe.Code != c {
			t.Fatalf("want %s, got %v", c, err)
		}
	}
	f, err := d.Decode()
	if err != nil || f.Kind != KindDone {
		t.Fatal(f, err)
	}
	if _, err := d.Decode(); err != io.EOF {
		t.Fatal(err)
	}
}

func TestTruncatedFrame(t *testing.T) {
	d := NewDecoder(strings.NewReader(`{"v":1,"kind":"te`))
	if _, err := d.Decode(); err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v", err)
	}
}

func TestMarshalRejects(t *testing.T) {
	if _, err := Marshal(Frame{}); err == nil {
		t.Fatal("kindless frame accepted")
	}
	if _, err := Marshal(Frame{Kind: KindText, Text: strings.Repeat("x", MaxFrame)}); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestEncoderConcurrentFramesStayWhole(t *testing.T) {
	var buf safeBuf
	enc := NewEncoder(&buf)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				enc.Encode(Frame{Kind: KindText, Text: strings.Repeat("q", 3000)})
			}
		}()
	}
	wg.Wait()
	d := NewDecoder(bytes.NewReader(buf.b.Bytes()))
	n := 0
	for {
		_, err := d.Decode()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 1600 {
		t.Fatalf("n=%d", n)
	}
}

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }

// blockWriter never returns until released, simulating a client that stopped reading.
type blockWriter struct{ release chan struct{} }

func (b blockWriter) Write(p []byte) (int, error) { <-b.release; return len(p), nil }

func TestWriterSlowPeerNeverBlocks(t *testing.T) {
	bw := blockWriter{make(chan struct{})}
	w := NewWriter(bw, 2)
	start := time.Now()
	var full bool
	for i := 0; i < 10; i++ {
		if err := w.Send(Frame{Kind: KindText, Text: "x"}); errors.Is(err, ErrQueueFull) {
			full = true
		}
	}
	if !full {
		t.Fatal("expected ErrQueueFull")
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("Send blocked")
	}
	close(bw.release)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(Frame{Kind: KindText}); !errors.Is(err, ErrClosed) {
		t.Fatalf("send after close: %v", err)
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestWriterWriteError(t *testing.T) {
	w := NewWriter(errWriter{}, 4)
	w.Send(Frame{Kind: KindText})
	deadline := time.Now().Add(time.Second)
	for {
		err := w.Send(Frame{Kind: KindText})
		if errors.Is(err, ErrClosed) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writer never reported closed")
		}
		time.Sleep(time.Millisecond)
	}
	if err := w.Close(); err == nil {
		t.Fatal("Close should return the write error")
	}
}

func TestSeqTracker(t *testing.T) {
	var tr SeqTracker
	if !tr.Accept(Frame{Session: "a", Seq: 1}) || !tr.Accept(Frame{Session: "a", Seq: 3}) {
		t.Fatal()
	}
	if tr.Accept(Frame{Session: "a", Seq: 3}) || tr.Accept(Frame{Session: "a", Seq: 2}) {
		t.Fatal("replay accepted")
	}
	if !tr.Accept(Frame{Session: "b", Seq: 1}) || !tr.Accept(Frame{Seq: 0}) {
		t.Fatal()
	}
}

func FuzzDecoder(f *testing.F) {
	f.Add([]byte(`{"v":1,"kind":"text","text":"hi"}` + "\n"))
	f.Add([]byte("garbage\n{\"v\":1,\"kind\":\"done\"}\n"))
	f.Add([]byte(`{"v":1,"kind":"tool_call","args":{"a":[1,2]}}`))
	f.Add([]byte("\n\r\n{"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d := NewDecoderSize(bytes.NewReader(data), 256)
		for i := 0; i < 10000; i++ {
			fr, err := d.Decode()
			if err == nil {
				// Anything we accept must re-encode and decode identically.
				b, merr := Marshal(fr)
				if merr != nil {
					continue
				}
				g, derr := NewDecoder(bytes.NewReader(b)).Decode()
				if derr != nil || g.Kind != fr.Kind {
					t.Fatalf("re-decode: %v", derr)
				}
				continue
			}
			if Recoverable(err) {
				continue
			}
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		t.Fatal("decoder did not terminate")
	})
}

func BenchmarkEncodeDecode4K(b *testing.B) {
	f := Frame{V: 1, Kind: KindText, Session: "s", Turn: 1, Seq: 1, Text: strings.Repeat("x", 4000)}
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	dec := NewDecoder(&buf)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		enc.Encode(f)
		if _, err := dec.Decode(); err != nil {
			b.Fatal(err)
		}
	}
}
