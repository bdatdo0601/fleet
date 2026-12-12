package obsplugin

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	persesStartupTimeout = 25 * time.Second
	persesReapInterval   = 15 * time.Second
)

// PersesManagerOpts configures scale-to-zero Perses lifecycle management.
type PersesManagerOpts struct {
	BinPath     string
	ConfigPath  string
	ListenAddr  string
	IdleTimeout time.Duration
	NowFn       func() time.Time
	StartCmdFn  func(ctx context.Context, bin string, args ...string) (*exec.Cmd, error)
	HealthURL   string
}

// PersesStatus reports whether Perses is awake and its idle configuration.
type PersesStatus struct {
	Running      bool   `json:"perses_running"`
	IdleTimeout  string `json:"idle_timeout"`
	LastActivity string `json:"last_activity,omitempty"`
}

// PersesManager starts Perses lazily on first UI request and stops it after IdleTimeout.
type PersesManager struct {
	binPath     string
	configPath  string
	listenAddr  string
	healthURL   string
	idleTimeout time.Duration
	nowFn       func() time.Time
	startCmdFn  func(ctx context.Context, bin string, args ...string) (*exec.Cmd, error)
	client      *http.Client

	mu           sync.Mutex
	cmd          *exec.Cmd
	exitCh       chan struct{}
	lastActivity time.Time
}

// NewPersesManager creates a scale-to-zero Perses process supervisor.
func NewPersesManager(opts PersesManagerOpts) *PersesManager {
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultPersesIdleTimeout
	}
	healthURL := opts.HealthURL
	if healthURL == "" && opts.ListenAddr != "" {
		healthURL = fmt.Sprintf("http://%s/api/v1/health", opts.ListenAddr)
	}
	startCmd := opts.StartCmdFn
	if startCmd == nil {
		startCmd = func(_ context.Context, bin string, args ...string) (*exec.Cmd, error) {
			cmd := exec.Command(bin, args...)
			cmd.Stdout = os.Stderr
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			return cmd, nil
		}
	}
	return &PersesManager{
		binPath:     opts.BinPath,
		configPath:  opts.ConfigPath,
		listenAddr:  opts.ListenAddr,
		healthURL:   healthURL,
		idleTimeout: idleTimeout,
		nowFn:       nowFn,
		startCmdFn:  startCmd,
		client:      &http.Client{Timeout: 1500 * time.Millisecond},
	}
}

// EnsureRunning starts Perses if stopped and waits until its health endpoint answers.
func (m *PersesManager) EnsureRunning(ctx context.Context) error {
	m.mu.Lock()
	if m.cmd != nil {
		m.lastActivity = m.nowFn()
		m.mu.Unlock()
		return nil
	}
	cmd, err := m.startCmdFn(
		ctx,
		m.binPath,
		"--config="+m.configPath,
		"--web.listen-address="+m.listenAddr,
	)
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("start perses: %w", err)
	}
	exitCh := make(chan struct{})
	m.cmd = cmd
	m.exitCh = exitCh
	m.lastActivity = m.nowFn()
	go func(c *exec.Cmd, done chan struct{}) {
		_ = c.Wait()
		close(done)
		m.mu.Lock()
		if m.cmd == c {
			m.cmd = nil
			m.exitCh = nil
		}
		m.mu.Unlock()
	}(cmd, exitCh)
	m.mu.Unlock()

	if err := m.waitHealthy(ctx, exitCh); err != nil {
		_ = m.Stop()
		return err
	}
	return nil
}

func (m *PersesManager) waitHealthy(ctx context.Context, exitCh <-chan struct{}) error {
	if m.healthURL == "" {
		return nil
	}
	deadline := time.NewTimer(persesStartupTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, m.healthURL, nil)
		if resp, err := m.client.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 400 {
				return nil
			}
		}
		select {
		case <-exitCh:
			return fmt.Errorf("perses exited before becoming healthy")
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for perses health at %s", m.healthURL)
		case <-ticker.C:
		}
	}
}

// Touch refreshes the last-activity timestamp while Perses is serving requests.
func (m *PersesManager) Touch() {
	m.mu.Lock()
	if m.cmd != nil {
		m.lastActivity = m.nowFn()
	}
	m.mu.Unlock()
}

// Stop terminates Perses immediately and returns whether it was running.
func (m *PersesManager) Stop() bool {
	m.mu.Lock()
	cmd := m.cmd
	exitCh := m.exitCh
	if cmd == nil {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()

	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	if exitCh != nil {
		select {
		case <-exitCh:
		case <-time.After(3 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-exitCh
		}
	}
	return true
}

// Status reports current Perses running state and activity metadata.
func (m *PersesManager) Status() PersesStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := PersesStatus{
		Running:     m.cmd != nil,
		IdleTimeout: m.idleTimeout.String(),
	}
	if !m.lastActivity.IsZero() {
		st.LastActivity = m.lastActivity.UTC().Format(time.RFC3339)
	}
	return st
}

// ReapOnce stops Perses if it has been idle for at least IdleTimeout.
func (m *PersesManager) ReapOnce() bool {
	m.mu.Lock()
	shouldStop := m.cmd != nil && !m.lastActivity.IsZero() && m.nowFn().Sub(m.lastActivity) >= m.idleTimeout
	m.mu.Unlock()
	if !shouldStop {
		return false
	}
	return m.Stop()
}

// RunReaper periodically enforces idle shutdown until ctx is canceled.
func (m *PersesManager) RunReaper(ctx context.Context) {
	ticker := time.NewTicker(persesReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.ReapOnce()
		}
	}
}
