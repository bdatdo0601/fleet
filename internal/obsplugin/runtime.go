// Package obsplugin implements the runtime supervisor for builtin:observability.
package obsplugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	defaultHost              = "127.0.0.1"
	defaultPort              = 18429
	defaultVMPort            = 18428
	defaultPersesPort        = 18430
	defaultVLPort            = 18431
	defaultVMMemoryLimit     = "128MB"
	defaultVMRetention       = "90d"
	defaultVLMemoryLimit     = "64MB"
	defaultVLRetention       = "30d"
	defaultPersesIdleTimeout = 10 * time.Minute
)

// Config holds runtime parameters for VictoriaMetrics, VictoriaLogs, Perses, and the HTTP proxy.
type Config struct {
	Host              string
	Port              int
	VMPort            int
	VLPort            int
	PersesPort        int
	VMMemoryLimit     string
	VMRetention       string
	VLMemoryLimit     string
	VLRetention       string
	PersesIdleTimeout time.Duration
	DataDir           string
	RuntimeDir        string
	StateDir          string
}

func envPort(key string, def int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 65535 {
			return n
		}
	}
	return def
}

// ConfigFromEnv constructs a validated Config from environment variables and defaults.
func ConfigFromEnv() (Config, error) {
	homeDir, _ := os.UserHomeDir()
	homeDir = cmp.Or(strings.TrimSpace(homeDir), os.Getenv("HOME"), ".")
	defaultData := filepath.Join(homeDir, ".local", "share", "observability")
	defaultRT := filepath.Join(paths.PluginsDir(paths.StateDir()), "observability", "runtime")

	idleTimeout := defaultPersesIdleTimeout
	if rawIdle := strings.TrimSpace(os.Getenv("PERSES_IDLE_TIMEOUT")); rawIdle != "" {
		d, err := time.ParseDuration(rawIdle)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("invalid PERSES_IDLE_TIMEOUT %q", rawIdle)
		}
		idleTimeout = d
	}
	return Config{
		Host:              cmp.Or(strings.TrimSpace(os.Getenv("HOST")), defaultHost),
		Port:              envPort("PORT", defaultPort),
		VMPort:            envPort("VM_PORT", defaultVMPort),
		VLPort:            envPort("VL_PORT", defaultVLPort),
		PersesPort:        envPort("PERSES_PORT", defaultPersesPort),
		VMMemoryLimit:     cmp.Or(strings.TrimSpace(os.Getenv("VM_MEMORY_LIMIT")), defaultVMMemoryLimit),
		VMRetention:       cmp.Or(strings.TrimSpace(os.Getenv("VM_RETENTION")), defaultVMRetention),
		VLMemoryLimit:     cmp.Or(strings.TrimSpace(os.Getenv("VL_MEMORY_LIMIT")), defaultVLMemoryLimit),
		VLRetention:       cmp.Or(strings.TrimSpace(os.Getenv("VL_RETENTION")), defaultVLRetention),
		PersesIdleTimeout: idleTimeout,
		DataDir:           cmp.Or(strings.TrimSpace(os.Getenv("DATA_DIR")), defaultData),
		RuntimeDir:        cmp.Or(strings.TrimSpace(os.Getenv("RUNTIME_DIR")), defaultRT),
		StateDir:          cmp.Or(strings.TrimSpace(os.Getenv("FLEET_STATE_DIR")), paths.StateDir()),
	}, nil
}

// Run starts VictoriaMetrics, VictoriaLogs, log tailing, plugin scraping, scale-to-zero Perses, and HTTP/MCP proxy.
func Run(ctx context.Context) error {
	cfg, err := ConfigFromEnv()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "vm"), 0o700); err != nil {
		return fmt.Errorf("prepare vm data dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "vl"), 0o700); err != nil {
		return fmt.Errorf("prepare vl data dir: %w", err)
	}

	persesFiles, err := PreparePersesConfig(cfg)
	if err != nil {
		return fmt.Errorf("prepare perses provisioning: %w", err)
	}
	pluginDashboards := SyncPluginDashboards(cfg.StateDir, persesFiles.ProvisioningDir)

	vmAddr := fmt.Sprintf("127.0.0.1:%d", cfg.VMPort)
	vlAddr := fmt.Sprintf("127.0.0.1:%d", cfg.VLPort)
	persesAddr := fmt.Sprintf("127.0.0.1:%d", cfg.PersesPort)

	vmBin := filepath.Join(cfg.RuntimeDir, "victoria-metrics-prod")
	vlBin := filepath.Join(cfg.RuntimeDir, "victoria-logs-prod")

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Go(func() {
		superviseBinary(runCtx, "victoria-metrics", vmBin, []string{
			"-httpListenAddr=" + vmAddr,
			"-storageDataPath=" + filepath.Join(cfg.DataDir, "vm"),
			"-retentionPeriod=" + cfg.VMRetention,
			"-memory.allowedBytes=" + cfg.VMMemoryLimit,
		})
	})
	wg.Go(func() {
		superviseBinary(runCtx, "victoria-logs", vlBin, []string{
			"-httpListenAddr=" + vlAddr,
			"-storageDataPath=" + filepath.Join(cfg.DataDir, "vl"),
			"-retentionPeriod=" + cfg.VLRetention,
			"-memory.allowedBytes=" + cfg.VLMemoryLimit,
		})
	})

	pm := NewPersesManager(PersesManagerOpts{
		BinPath:     filepath.Join(cfg.RuntimeDir, "perses"),
		ConfigPath:  persesFiles.ConfigPath,
		ListenAddr:  persesAddr,
		IdleTimeout: cfg.PersesIdleTimeout,
	})
	wg.Go(func() {
		pm.RunReaper(runCtx)
	})

	tailer := NewLogTailer(cfg.StateDir, "http://"+vlAddr)
	wg.Go(func() {
		tailer.Run(runCtx)
	})

	scraper := NewPluginScraper(cfg.StateDir, "http://"+vmAddr)
	wg.Go(func() {
		scraper.Run(runCtx)
	})

	handler, err := NewProxyHandler(ProxyOpts{
		VMBaseURL:        "http://" + vmAddr,
		VLBaseURL:        "http://" + vlAddr,
		PersesBaseURL:    "http://" + persesAddr,
		Perses:           pm,
		Tailer:           tailer,
		Scraper:          scraper,
		PluginDashboards: pluginDashboards,
	})
	if err != nil {
		return err
	}

	listenAddr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen observability proxy %s: %w", listenAddr, err)
	}
	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return runCtx },
	}
	_, _ = fmt.Fprintf(os.Stderr, "observability plugin listening on %s (vm=%s vl=%s perses=%s idle=%s)\n", listenAddr, vmAddr, vlAddr, persesAddr, cfg.PersesIdleTimeout)

	errCh := make(chan error, 1)
	go func() {
		if sErr := srv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			errCh <- sErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, shutCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
		_ = pm.Stop()
		cancel()
		wg.Wait()
		return nil
	case sErr := <-errCh:
		_ = pm.Stop()
		cancel()
		wg.Wait()
		return sErr
	}
}

func superviseBinary(ctx context.Context, label, binPath string, args []string) {
	for {
		if ctx.Err() != nil {
			return
		}
		cmd := exec.Command(binPath, args...)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "%s start error: %v\n", label, err)
		} else {
			waitDone := make(chan struct{})
			var waitErr error
			go func() {
				waitErr = cmd.Wait()
				close(waitDone)
			}()
			select {
			case <-ctx.Done():
				if cmd.Process != nil {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
				select {
				case <-waitDone:
				case <-time.After(3 * time.Second):
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					<-waitDone
				}
				return
			case <-waitDone:
				if waitErr != nil {
					_, _ = fmt.Fprintf(os.Stderr, "%s exited: %v\n", label, waitErr)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
