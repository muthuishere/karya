// Package mcp implements `karya mcp`, a stdio JSON-RPC 2.0 MCP server exposing
// Karya's 6 thread orchestration tools with byte-identical schemas to the
// coordinator tools, backed by the running karyad server.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/muthuishere/karya/core/client"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// CallFunc dispatches one thread_op request to karyad (replaceable in tests).
type CallFunc func(ctx context.Context, session string, req server.ThreadOpRequest) (server.ThreadOpResponse, error)

// Main serves MCP JSON-RPC 2.0 on stdio.
func Main(args []string) int {
	dir, _ := os.Getwd()
	session := "default"
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--dir" && i+1 < len(args):
			i++
			dir = args[i]
		case strings.HasPrefix(args[i], "--dir="):
			dir = strings.TrimPrefix(args[i], "--dir=")
		case args[i] == "--session" && i+1 < len(args):
			i++
			session = args[i]
		case strings.HasPrefix(args[i], "--session="):
			session = strings.TrimPrefix(args[i], "--session=")
		case args[i] == "-h" || args[i] == "--help":
			fmt.Fprintln(os.Stdout, "usage: karya mcp [--dir <path>] [--session <id>]")
			return 0
		}
	}
	call := func(ctx context.Context, sess string, req server.ThreadOpRequest) (server.ThreadOpResponse, error) {
		conn, err := client.Ensure(ctx, dir, client.ExecSpawn, 5*time.Second)
		if err != nil {
			return server.ThreadOpResponse{}, err
		}
		defer conn.Close()
		b, _ := json.Marshal(req)
		seq, err := conn.Send(wire.Frame{Kind: wire.KindQuery, Query: "thread_op", Session: sess, Text: string(b)})
		if err != nil {
			return server.ThreadOpResponse{}, err
		}
		for {
			f, err := conn.Recv()
			if err != nil {
				return server.ThreadOpResponse{}, err
			}
			if f.Kind == wire.KindResult && f.ReplyTo == seq {
				var out server.ThreadOpResponse
				if json.Unmarshal([]byte(f.Output), &out) == nil && (out.OK || out.Error != "") {
					return out, nil
				}
				if f.IsError {
					return server.ThreadOpResponse{OK: false, Error: f.Output}, nil
				}
				return server.ThreadOpResponse{OK: true, Output: f.Output}, nil
			}
		}
	}
	if err := ServeStdio(context.Background(), os.Stdin, os.Stdout, session, nil, call); err != nil {
		fmt.Fprintf(os.Stderr, "karya mcp: %v\n", err)
		return 1
	}
	return 0
}

// ServeStdio reads newline-delimited JSON-RPC 2.0 MCP requests from r and writes responses to w.
func ServeStdio(ctx context.Context, r io.Reader, w io.Writer, session string, agentNames []string, call CallFunc) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		resp, send := HandleRequest(ctx, []byte(line), session, agentNames, call)
		if send {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// HandleRequest handles one MCP JSON-RPC 2.0 request.
func HandleRequest(ctx context.Context, raw []byte, session string, agentNames []string, call CallFunc) (rpcResponse, bool) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}, true
	}
	// Notifications have no id and expect no reply.
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return rpcResponse{}, false
	}
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "karya", "version": "1"},
			},
		}, true
	case "tools/list":
		specs := server.ThreadToolSpecs(agentNames)
		tools := make([]map[string]any, 0, len(specs))
		for _, t := range specs {
			tools = append(tools, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
			})
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": tools}}, true
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}, true
		}
		if call == nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: errors.New("no thread dispatcher").Error()}}, true
		}
		opResp, err := call(ctx, session, server.ThreadOpRequest{Op: p.Name, Args: p.Arguments})
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []any{map[string]any{"type": "text", "text": err.Error()}},
				},
			}, true
		}
		text := opResp.Output
		if !opResp.OK {
			text = opResp.Error
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"isError": !opResp.OK,
				"content": []any{map[string]any{"type": "text", "text": text}},
			},
		}, true
	default:
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}, true
	}
}
