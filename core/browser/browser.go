package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNoBrowser means no Chromium-family browser is installed.
var ErrNoBrowser = errors.New("browser: no Chrome, Chromium, Brave or Edge found (set KARYA_BROWSER to a browser path)")

// Browser is one headless browser on Karya's own profile, started on first
// use. If a browser is already running on that profile (left by an earlier
// server), its DevTools port is found and reused instead of starting another.
type Browser struct {
	mu  sync.Mutex
	c   *conn
	cmd *exec.Cmd // nil when attached to one we did not start
	dir string
}

// Ensure returns a live connection, starting the browser if needed.
func (b *Browser) ensure(ctx context.Context) (*conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.c != nil {
		select {
		case <-b.c.done:
			b.c = nil
		default:
			return b.c, nil
		}
	}
	f, ok := Discover()
	if !ok {
		return nil, ErrNoBrowser
	}
	dir, err := ProfileDir(f)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b.dir = dir
	if ws, err := activeWS(ctx, dir); err == nil {
		if c, err := dial(ctx, ws); err == nil {
			b.c = c
			return c, nil
		}
	}
	os.Remove(filepath.Join(dir, "DevToolsActivePort"))
	cmd := exec.Command(f.Path,
		"--headless=new",
		"--remote-debugging-port=0", // the OS picks; the port is written to DevToolsActivePort
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir="+dir,
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking",
		"--disable-sync", "--mute-audio", "--window-size=1280,900",
		"about:blank")
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("browser: start %s: %w", f.Name, err)
	}
	b.cmd = cmd
	deadline := time.Now().Add(15 * time.Second)
	for {
		if ws, err := activeWS(ctx, dir); err == nil {
			c, err := dial(ctx, ws)
			if err != nil {
				return nil, err
			}
			b.c = c
			return c, nil
		}
		if time.Now().After(deadline) {
			b.kill()
			return nil, fmt.Errorf("browser: %s did not open its DevTools port", f.Name)
		}
		select {
		case <-ctx.Done():
			b.kill()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// activeWS reads the profile's DevToolsActivePort and confirms the port
// answers, returning the browser websocket URL.
func activeWS(ctx context.Context, dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || port <= 0 {
		return "", errors.New("browser: bad DevToolsActivePort")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		WS string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || v.WS == "" {
		return "", errors.New("browser: no websocket url")
	}
	return v.WS, nil
}

// Close shuts the browser down if this server started it.
func (b *Browser) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.c != nil {
		if b.cmd != nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			b.c.call(ctx, "", "Browser.close", nil, nil)
			cancel()
		}
		b.c.close()
		b.c = nil
	}
	b.kill()
}

func (b *Browser) kill() {
	if b.cmd == nil || b.cmd.Process == nil {
		return
	}
	done := make(chan struct{})
	go func() { b.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		killGroup(b.cmd)
		<-done
	}
	b.cmd = nil
}
