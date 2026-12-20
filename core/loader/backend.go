package loader

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Backend is the overlay fetched from the backend URL. It wins any field both
// it and local config set. Keys never travel in it; they stay in the
// environment.
type Backend struct {
	BaseURL string                     `json:"baseURL,omitempty"`
	Style   string                     `json:"style,omitempty"` // "openai" | "anthropic"
	Model   string                     `json:"model,omitempty"`
	Prompt  string                     `json:"prompt,omitempty"`
	MCP     map[string]json.RawMessage `json:"mcp,omitempty"` // same entry shapes as local
	// CompactFraction is the S8 threshold, stored here once measured.
	CompactFraction float64 `json:"compactFraction,omitempty"`
	// ContextWindow is the model's context size in tokens.
	ContextWindow int `json:"contextWindow,omitempty"`
}

// FetchBackend GETs the overlay JSON with a hard deadline. The caller decides
// what a failure means: the server reports config-ready separately from
// socket-ready and refuses turns while a configured backend is unavailable.
func FetchBackend(ctx context.Context, url string, timeout time.Duration) (*Backend, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("backend request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("backend fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("backend fetch: status %d", resp.StatusCode)
	}
	var b Backend
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&b); err != nil {
		return nil, fmt.Errorf("backend decode: %w", err)
	}
	return &b, nil
}
