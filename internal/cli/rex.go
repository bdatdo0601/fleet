package cli

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const rexAppBundlePrefix = "/Applications/Rex.app/"

func cmdRex(args []string, cio *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet rex connect|ls|lock")
	}
	switch args[0] {
	case "connect":
		return cmdRexConnect(args[1:], cio)
	case "ls":
		return cmdRexLS(args[1:], cio)
	case "lock":
		return cmdRexLock(args[1:], cio)
	default:
		return fmt.Errorf("unknown rex subcommand %q (expected connect|ls|lock)", args[0])
	}
}

func rexAuthHeaders() map[string]string {
	if tok := auth.ReadCLISessionToken(); tok != "" {
		return map[string]string{auth.HeaderCLISession: tok}
	}
	return nil
}

type rexCreateLeaseResp struct {
	Lease  registry.RexLease `json:"lease"`
	Token  string            `json:"token"`
	RexURL string            `json:"rex_url"`
}

func cmdRexLS(args []string, cio *IO) error {
	fs := flag.NewFlagSet("rex ls", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "lighthouse API URL override")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	api, err := client.ResolveAPI(strings.TrimSpace(*apiFlag))
	if err != nil {
		return err
	}
	var out struct {
		Leases []registry.RexLease `json:"leases"`
	}
	if err := client.CallContext(context.Background(), api, http.MethodGet, "/v1/rex/leases", nil, 15*time.Second, rexAuthHeaders(), &out); err != nil {
		return err
	}
	if len(out.Leases) == 0 {
		cio.printf("No active Rex leases.\n")
		return nil
	}
	for _, l := range out.Leases {
		cio.printf("%s\t%s -> %s\t%s (%d)\texpires %s\n", l.ID, l.CallerDevice, l.TargetDevice, l.TrustTier, l.TrustScore, l.ExpiresAt)
	}
	return nil
}

func cmdRexLock(args []string, cio *IO) error {
	fs := flag.NewFlagSet("rex lock", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "lighthouse API URL override")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet rex lock <mac|lease_id>")
	}
	target := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI(strings.TrimSpace(*apiFlag))
	if err != nil {
		return err
	}
	ctx := context.Background()
	hdrs := rexAuthHeaders()

	var listResp struct {
		Leases []registry.RexLease `json:"leases"`
	}
	if err := client.CallContext(ctx, api, http.MethodGet, "/v1/rex/leases", nil, 15*time.Second, hdrs, &listResp); err != nil {
		return err
	}
	var ids []string
	for _, l := range listResp.Leases {
		if l.ID == target || strings.EqualFold(l.TargetDevice, target) {
			ids = append(ids, l.ID)
		}
	}
	if len(ids) == 0 {
		// Fall back to direct DELETE in case target is an exact lease ID not returned by list.
		ids = []string{target}
	}
	for _, id := range ids {
		if err := client.CallContext(ctx, api, http.MethodDelete, "/v1/rex/leases/"+url.PathEscape(id), nil, 15*time.Second, hdrs, nil); err != nil {
			return err
		}
		cio.printf("Locked Rex lease %s\n", id)
	}
	return nil
}

func validateRexEndpointURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			return nil, fmt.Errorf("server endpoint %q must not include a password", rawURL)
		}
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("unsupported rex endpoint scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host in rex endpoint %q", rawURL)
	}
	return u, nil
}

func createRexSocketDir() (dir, sockPath string, err error) {
	base := filepath.Join(paths.LocalStateRoot(), "fleet-rex")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", err
	}
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", "", err
	}
	dir = filepath.Join(base, hex.EncodeToString(rnd[:]))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", "", err
	}
	sockPath = filepath.Join(dir, "rex.sock")
	return dir, sockPath, nil
}

func checkRexPeerAllowed(conn net.Conn, childPID int, allowApp bool) error {
	pid, err := getUnixPeerPID(conn)
	if err != nil {
		return err
	}
	if allowApp {
		exe, err := extractPeerExePathDarwin(pid)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(exe, rexAppBundlePrefix) {
			return fmt.Errorf("peer pid %d (%s) is not under %s", pid, exe, rexAppBundlePrefix)
		}
		return nil
	}
	if childPID <= 0 || pid != childPID {
		return fmt.Errorf("peer pid %d does not match allowed child pid %d", pid, childPID)
	}
	return nil
}

type rexLocalProxy struct {
	targetURL  *url.URL
	token      string
	tlsCfg     *tls.Config
	childPID   atomic.Int64
	allowApp   bool
	verifyPeer func(net.Conn) error
}

func (p *rexLocalProxy) dialUpstream(ctx context.Context) (net.Conn, error) {
	host := p.targetURL.Hostname()
	port := p.targetURL.Port()
	if port == "" {
		if p.targetURL.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	d := &net.Dialer{Timeout: 10 * time.Second}
	if p.targetURL.Scheme == "https" {
		cfg := p.tlsCfg
		if cfg == nil {
			cfg = client.PQClientTLSConfig(host)
		} else {
			cfg = cfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = host
			}
		}
		return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", addr)
	}
	return d.DialContext(ctx, "tcp", addr)
}

func (p *rexLocalProxy) handleConn(ctx context.Context, clientConn net.Conn) {
	defer func() { _ = clientConn.Close() }()
	verify := p.verifyPeer
	if verify == nil {
		verify = func(c net.Conn) error {
			return checkRexPeerAllowed(c, int(p.childPID.Load()), p.allowApp)
		}
	}
	if err := verify(clientConn); err != nil {
		return
	}
	br := bufio.NewReader(clientConn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	upConn, err := p.dialUpstream(ctx)
	if err != nil {
		_, _ = io.WriteString(clientConn, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: application/json\r\n\r\n{\"error\":\"rex upstream unavailable\"}")
		return
	}
	defer func() { _ = upConn.Close() }()

	req.Host = p.targetURL.Host
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.Header.Del("Origin")
	req.Header.Del("Sec-Fetch-Site")
	req.Header.Del("Sec-Fetch-Mode")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	if err := req.Write(upConn); err != nil {
		return
	}
	upReader := bufio.NewReader(upConn)
	resp, err := http.ReadResponse(upReader, req)
	if err != nil {
		return
	}
	if err := resp.Write(clientConn); err != nil {
		_ = resp.Body.Close()
		return
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(clientConn, upReader); done <- struct{}{} }()
		go func() { _, _ = io.Copy(upConn, br); done <- struct{}{} }()
		<-done
		return
	}
	_ = resp.Body.Close()
}

func (p *rexLocalProxy) serve(ctx context.Context, ln net.Listener) {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go p.handleConn(ctx, c)
	}
}

func cmdRexConnect(args []string, cio *IO) error {
	var fsArgs, rexArgs []string
	if idx := slicesIndex(args, "--"); idx >= 0 {
		fsArgs = args[:idx]
		rexArgs = args[idx+1:]
	} else {
		fsArgs = args
	}

	fs := flag.NewFlagSet("rex connect", flag.ContinueOnError)
	ttl := fs.Int("ttl", 0, "requested lease TTL in minutes (clamped by trust score and node policy)")
	allowApp := fs.Bool("allow-app", false, "allow /Applications/Rex.app/ to attach instead of spawning a direct rex child")
	apiFlag := fs.String("api", "", "lighthouse API URL override")
	pos, err := parseFlagsInterspersed(fs, fsArgs)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet rex connect <mac> [--ttl N] [--allow-app] [-- <rex-args>]")
	}
	mac := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI(strings.TrimSpace(*apiFlag))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hdrs := rexAuthHeaders()
	body := map[string]any{
		"target_device": mac,
		"auth_mode":     "bearer_token",
	}
	if *ttl > 0 {
		body["ttl_minutes"] = *ttl
	}
	var created rexCreateLeaseResp
	if err := client.CallContext(ctx, api, http.MethodPost, "/v1/rex/leases", body, 20*time.Second, hdrs, &created); err != nil {
		return err
	}
	defer func() {
		if created.Lease.ID != "" {
			revCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = client.CallContext(revCtx, api, http.MethodDelete, "/v1/rex/leases/"+url.PathEscape(created.Lease.ID), nil, 5*time.Second, hdrs, nil)
			cancel()
		}
	}()

	rawTarget := cmp.Or(strings.TrimSpace(created.RexURL), api)
	targetURL, err := validateRexEndpointURL(rawTarget)
	if err != nil {
		return err
	}
	dir, sockPath, err := createRexSocketDir()
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	defer func() { _ = ln.Close() }()

	proxy := &rexLocalProxy{
		targetURL: targetURL,
		token:     created.Token, // kept strictly in memory
		allowApp:  *allowApp,
	}
	proxyCtx, cancelProxy := context.WithCancel(ctx)
	defer cancelProxy()
	go proxy.serve(proxyCtx, ln)

	if *allowApp && len(rexArgs) == 0 {
		cio.printf("Rex lease %s active for %s (score %d, %s)\n", created.Lease.ID, mac, created.Lease.TrustScore, created.Lease.TrustTier)
		cio.printf("Socket: unix://%s\n", sockPath)
		<-ctx.Done()
		return nil
	}

	cmdArgs := append([]string{"-S", "unix://" + sockPath}, rexArgs...)
	cmd := exec.CommandContext(ctx, "rex", cmdArgs...)
	cmd.Stdin = cio.Stdin
	cmd.Stdout = cio.Stdout
	cmd.Stderr = cio.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch rex: %w", err)
	}
	proxy.childPID.Store(int64(cmd.Process.Pid))
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	return nil
}

func slicesIndex(s []string, want string) int {
	for i, v := range s {
		if v == want {
			return i
		}
	}
	return -1
}
