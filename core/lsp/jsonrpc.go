// Package lsp is Karya's language-server client: a small JSON-RPC 2.0
// client over stdio with LSP's Content-Length framing, a per-server
// lifecycle (lazy start, restart cap, ContentModified retry), document sync
// and a diagnostics store. It knows gopls out of the box and runs any other
// server the user declares in the machine config.
//
// It does not link toolnexus; core/server wraps it as the lsp tool.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Error codes the client cares about.
const (
	CodeMethodNotFound  = -32601
	CodeContentModified = -32801
	CodeRequestCancel   = -32800
)

// RPCError is a JSON-RPC error response.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("lsp error %d: %s", e.Code, e.Message) }

// ErrClosed is returned for calls on a connection whose stream ended.
var ErrClosed = errors.New("lsp: connection closed")

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Handlers answer what the server sends. OnRequest's result is sent back
// as is (nil = JSON null); a non-nil error is sent as an RPC error. Every
// server request gets an answer: a server that waits on one stalls.
type Handlers struct {
	OnNotify  func(method string, params json.RawMessage)
	OnRequest func(method string, params json.RawMessage) (any, *RPCError)
}

// Conn is one JSON-RPC connection.
type Conn struct {
	w   io.Writer
	wmu sync.Mutex
	r   *bufio.Reader
	h   Handlers

	mu      sync.Mutex
	next    int64
	pending map[string]chan *message
	done    chan struct{}
	err     error
}

// NewConn starts reading r on its own goroutine.
func NewConn(r io.Reader, w io.Writer, h Handlers) *Conn {
	c := &Conn{w: w, r: bufio.NewReaderSize(r, 64<<10), h: h,
		pending: map[string]chan *message{}, done: make(chan struct{})}
	go c.loop()
	return c
}

// Done is closed when the stream ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the stream ended (after Done).
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// MaxMessage caps one message body: a broken or hostile server must not
// make the client allocate whatever its Content-Length claims.
const MaxMessage = 256 << 20

// ReadMessage reads one framed message body.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	n := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if n < 0 {
				continue // tolerate stray blank lines between messages
			}
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err = strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 0 || n > MaxMessage {
				return nil, fmt.Errorf("lsp: bad Content-Length %q", v)
			}
		}
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}

// WriteMessage frames and writes one body.
func WriteMessage(w io.Writer, body []byte) error {
	if _, err := fmt.Fprintf(w, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

func (c *Conn) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return WriteMessage(c.w, b)
}

func (c *Conn) loop() {
	var err error
	for {
		var body []byte
		body, err = ReadMessage(c.r)
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(body, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			go c.answer(m)
		case m.Method != "":
			if c.h.OnNotify != nil {
				c.h.OnNotify(m.Method, m.Params)
			}
		case len(m.ID) > 0:
			c.mu.Lock()
			ch := c.pending[string(m.ID)]
			delete(c.pending, string(m.ID))
			c.mu.Unlock()
			if ch != nil {
				ch <- &m
			}
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = ErrClosed
	}
	c.mu.Lock()
	c.err = err
	c.pending = map[string]chan *message{}
	c.mu.Unlock()
	close(c.done)
}

func (c *Conn) answer(m message) {
	var res any
	var rerr *RPCError
	if c.h.OnRequest != nil {
		res, rerr = c.h.OnRequest(m.Method, m.Params)
	} else {
		rerr = &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + m.Method}
	}
	out := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if rerr != nil {
		out["error"] = rerr
	} else {
		out["result"] = res
	}
	_ = c.send(out)
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	select {
	case <-c.done:
		return ErrClosed
	default:
	}
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// Call sends a request and decodes its result into out (may be nil). A
// cancelled ctx sends $/cancelRequest and returns ctx's error.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return ErrClosed
	default:
	}
	c.next++
	id := c.next
	key := strconv.FormatInt(id, 10)
	ch := make(chan *message, 1)
	c.pending[key] = ch
	c.mu.Unlock()
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := c.send(req); err != nil {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
		_ = c.Notify("$/cancelRequest", map[string]any{"id": id})
		return ctx.Err()
	case <-c.done:
		return ErrClosed
	}
}
