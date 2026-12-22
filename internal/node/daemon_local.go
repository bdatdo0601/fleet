package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/version"
)

func probeUDSListening(sockPath string) bool {
	p := strings.TrimSpace(sockPath)
	if p == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", p, 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (d *Daemon) startLocalUDSServer(sockPath string) (*http.Server, os.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, nil, err
	}
	if probeUDSListening(sockPath) {
		return nil, nil, fmt.Errorf("node socket %s is already active", sockPath)
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", sockPath, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = os.Chmod(sockPath, 0o600)
	sockInfo, _ := os.Stat(sockPath)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /hook", d.handleLocalHook)
	mux.HandleFunc("GET /status", d.handleLocalStatus)
	mux.HandleFunc("POST /mcp/rpc", d.handleLocalMCPRPC)
	mux.HandleFunc("GET /browser/status", d.handleLocalBrowserStatus)
	mux.HandleFunc("POST /browser/ensure", d.handleLocalBrowserEnsure)
	mux.HandleFunc("POST /browser/stop", d.handleLocalBrowserStop)
	mux.HandleFunc("POST /browser/restart", d.handleLocalBrowserRestart)
	mux.HandleFunc("POST /browser/open", d.handleLocalBrowserOpen)
	mux.HandleFunc("POST /rex/proxy/register", d.handleLocalRexProxyRegister)
	mux.HandleFunc("POST /rex/proxy/close", d.handleLocalRexProxyClose)
	mux.HandleFunc("GET /rex/proxy/status", d.handleLocalRexProxyStatus)

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_, _ = fmt.Fprintf(d.opts.Stderr, "fleet node uds error: %v\n", err)
		}
	}()
	return srv, sockInfo, nil
}

func (d *Daemon) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	d.connMu.Lock()
	connected := d.conn != nil
	d.connMu.Unlock()
	d.mu.Lock()
	count := len(d.sessions)
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device":    d.device,
		"connected": connected,
		"sessions":  count,
		"version":   version.String(),
		"browser":   d.browserManager().Status(r.Context()),
	})
}
