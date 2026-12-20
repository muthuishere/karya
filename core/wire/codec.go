package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ErrFrameTooLarge is returned by Decode for a line longer than the limit.
// The oversize line has been consumed; the next Decode is aligned on the
// following frame.
var ErrFrameTooLarge = errors.New("wire: frame exceeds max size")

// ErrClosed is returned by Writer.Send after Close or a write failure.
var ErrClosed = errors.New("wire: writer closed")

// ErrQueueFull is returned by Writer.Send when the peer is not draining.
var ErrQueueFull = errors.New("wire: send queue full (slow peer)")

// FrameError codes. Local diagnostics only; they are never sent on the wire.
const (
	CodeMalformed = "malformed" // frame did not parse
	CodeTooLarge  = "too_large" // frame exceeded MaxFrame
	CodeVersion   = "version"   // unsupported v
)

// FrameError is a recoverable per-frame error: the bad line was consumed and
// the stream is still aligned. Use errors.As to detect it.
type FrameError struct {
	Code string // CodeMalformed, CodeVersion, CodeTooLarge
	Err  error
	Line int64 // 1-based frame number on this stream
}

func (e *FrameError) Error() string {
	return fmt.Sprintf("wire: frame %d: %s: %v", e.Line, e.Code, e.Err)
}
func (e *FrameError) Unwrap() error { return e.Err }

// Recoverable reports whether err leaves the stream usable (the caller may
// keep calling Decode).
func Recoverable(err error) bool {
	var fe *FrameError
	return errors.As(err, &fe)
}

// Decoder reads frames. Not safe for concurrent use; one reader goroutine
// per connection.
type Decoder struct {
	r    *bufio.Reader
	max  int
	line int64
	buf  []byte
}

// NewDecoder returns a Decoder with the MaxFrame limit.
func NewDecoder(r io.Reader) *Decoder { return NewDecoderSize(r, MaxFrame) }

// NewDecoderSize returns a Decoder with a custom frame limit (bytes,
// newline excluded).
func NewDecoderSize(r io.Reader, max int) *Decoder {
	return &Decoder{r: bufio.NewReaderSize(r, 64<<10), max: max}
}

// Decode reads the next frame.
//
// Errors:
//   - io.EOF: clean end of stream between frames.
//   - io.ErrUnexpectedEOF: stream ended inside a frame.
//   - *FrameError (Recoverable): oversize, malformed JSON, missing kind, or
//     wrong version. The line is skipped and the stream stays aligned.
//   - anything else: transport error; stop.
//
// Blank lines are skipped. A trailing '\r' is tolerated.
func (d *Decoder) Decode() (Frame, error) {
	for {
		line, err := d.readLine()
		if err != nil {
			return Frame{}, err
		}
		line = bytes.TrimRight(line, "\r")
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var f Frame
		if err := json.Unmarshal(line, &f); err != nil {
			return Frame{}, &FrameError{Code: CodeMalformed, Err: err, Line: d.line}
		}
		if f.Kind == "" {
			return Frame{}, &FrameError{Code: CodeMalformed, Err: errors.New("missing kind"), Line: d.line}
		}
		if f.V != Version {
			return f, &FrameError{Code: CodeVersion, Err: fmt.Errorf("v=%d, want %d", f.V, Version), Line: d.line}
		}
		return f, nil
	}
}

// readLine returns one line without its '\n'. The returned slice is valid
// until the next call.
func (d *Decoder) readLine() ([]byte, error) {
	d.buf = d.buf[:0]
	tooBig := false
	for {
		chunk, err := d.r.ReadSlice('\n')
		if !tooBig {
			if len(d.buf)+len(chunk) > d.max+1 { // +1 for the '\n'
				tooBig = true
				d.buf = d.buf[:0]
			} else {
				d.buf = append(d.buf, chunk...)
			}
		}
		switch {
		case err == nil:
			d.line++
			if tooBig {
				return nil, &FrameError{Code: CodeTooLarge, Err: ErrFrameTooLarge, Line: d.line}
			}
			return d.buf[:len(d.buf)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(d.buf) == 0 && !tooBig && len(chunk) == 0 {
				return nil, io.EOF
			}
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// Marshal encodes f as one frame line including the trailing '\n'. It sets
// V if unset and rejects frames over MaxFrame. encoding/json escapes '\n'
// inside strings, so the only raw newline is the terminator.
func Marshal(f Frame) ([]byte, error) {
	if f.V == 0 {
		f.V = Version
	}
	if f.Kind == "" {
		return nil, errors.New("wire: frame without kind")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f); err != nil { // Encode appends '\n'
		return nil, err
	}
	if b.Len()-1 > MaxFrame {
		return nil, ErrFrameTooLarge
	}
	return b.Bytes(), nil
}

// Encoder writes frames synchronously. Safe for concurrent use (a mutex keeps
// each frame contiguous), but the intended shape is one writer per
// connection; see Writer for a non-blocking queue.
type Encoder struct {
	mu sync.Mutex
	w  io.Writer
}

// NewEncoder wraps w.
func NewEncoder(w io.Writer) *Encoder { return &Encoder{w: w} }

// Encode writes one frame fully (looping on short writes).
func (e *Encoder) Encode(f Frame) error {
	b, err := Marshal(f)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return writeFull(e.w, b)
}

func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

// Writer owns the single writer goroutine for a connection. Send never
// blocks on the network: a peer that stops reading fills the queue and Send
// returns ErrQueueFull, so engine work (cancel especially) is never stuck
// behind a slow client. Frames are written in Send order.
type Writer struct {
	q       chan []byte
	done    chan struct{}
	mu      sync.Mutex
	closed  bool // no more Send
	qclosed bool
	err     error
}

// NewWriter starts the writer goroutine with a queue of depth frames.
func NewWriter(w io.Writer, depth int) *Writer {
	wr := &Writer{q: make(chan []byte, depth), done: make(chan struct{})}
	go wr.loop(w)
	return wr
}

func (wr *Writer) loop(w io.Writer) {
	defer close(wr.done)
	for b := range wr.q {
		if err := writeFull(w, b); err != nil {
			wr.mu.Lock()
			wr.err, wr.closed = err, true
			wr.mu.Unlock()
			return // Send is non-blocking and checks closed, so nobody waits on q
		}
	}
}

// Send marshals and queues f.
func (wr *Writer) Send(f Frame) error {
	b, err := Marshal(f)
	if err != nil {
		return err
	}
	wr.mu.Lock()
	defer wr.mu.Unlock()
	if wr.closed {
		if wr.err != nil {
			return fmt.Errorf("%w: %v", ErrClosed, wr.err)
		}
		return ErrClosed
	}
	select {
	case wr.q <- b:
		return nil
	default:
		return ErrQueueFull
	}
}

// Close stops accepting frames, flushes the queue and waits for the writer
// goroutine. It returns the first write error, if any.
func (wr *Writer) Close() error {
	wr.mu.Lock()
	wr.closed = true
	if !wr.qclosed {
		wr.qclosed = true
		close(wr.q)
	}
	wr.mu.Unlock()
	<-wr.done
	wr.mu.Lock()
	defer wr.mu.Unlock()
	return wr.err
}
