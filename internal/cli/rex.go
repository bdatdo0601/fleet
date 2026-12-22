package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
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
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const rexAppBundlePrefix = "/Applications/Rex.app/"

var (
	rexAutoLoginFn = func(cio *IO) error {
		return runAuthCLILogin(nil, cio, time.Second)
	}
	openRexAppFn = func() {
		if runtime.GOOS == "darwin" {
			_ = exec.Command("open", "-a", "/Applications/Rex.app").Start()
		}
	}
)

func cmdRex(args []string, cio *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet rex connect|ls|lock|lockdown")
	}
	switch args[0] {
	case "connect":
		return cmdRexConnect(args[1:], cio)
	case "ls":
		return cmdRexLS(args[1:], cio)
	case "lock":
		return cmdRexLock(args[1:], cio)
	case "lockdown":
		return cmdRexLockAll("", cio)
	default:
		return fmt.Errorf("unknown rex subcommand %q (expected connect|ls|lock|lockdown)", args[0])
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

func callNodeRexUDS(method, path string, reqBody, out any, timeout time.Duration) (dialed bool, err error) {
	sockPath := paths.NodeSocketPath()
	var bodyReader io.Reader
	if reqBody != nil {
		raw, mErr := json.Marshal(reqBody)
		if mErr != nil {
			return false, mErr
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://node"+path, bodyReader)
	if err != nil {
		return false, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := nodeUDSClient(sockPath, timeout).Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return true, err
	}
	if resp.StatusCode >= 400 {
		var errResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &errResp) == nil && errResp.Error != "" {
			return true, errors.New(errResp.Error)
		}
		return true, fmt.Errorf("node %s %s failed (HTTP %d)", method, path, resp.StatusCode)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return true, err
		}
	}
	return true, nil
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
	} else {
		for _, l := range out.Leases {
			cio.printf("%s\t%s -> %s\t%s (%d)\texpires %s\n", l.ID, l.CallerDevice, l.TargetDevice, l.TrustTier, l.TrustScore, l.ExpiresAt)
		}
	}
	var local struct {
		Proxies []node.RexLocalProxyInfo `json:"proxies"`
	}
	if dialed, uErr := callNodeRexUDS(http.MethodGet, "/rex/proxy/status", nil, &local, 3*time.Second); dialed && uErr == nil && len(local.Proxies) > 0 {
		for _, p := range local.Proxies {
			cio.printf("local\t%s\tunix://%s\texpires %s\n", p.TargetDevice, p.SocketPath, p.ExpiresAt)
		}
	}
	return nil
}

func cmdRexLockAll(apiOverride string, cio *IO) error {
	var localResp struct {
		Closed int `json:"closed"`
	}
	localDialed, localErr := callNodeRexUDS(http.MethodPost, "/rex/proxy/close", node.RexLocalProxyCloseReq{All: true}, &localResp, 5*time.Second)

	api, apiErr := client.ResolveAPI(strings.TrimSpace(apiOverride))
	var hubErr error
	var hubResp struct {
		OK      bool `json:"ok"`
		Revoked int  `json:"revoked"`
	}
	if apiErr != nil {
		hubErr = apiErr
	} else {
		hubErr = client.CallContext(context.Background(), api, http.MethodPost, "/v1/rex/leases/revoke-all", nil, 15*time.Second, rexAuthHeaders(), &hubResp)
	}
	if localDialed && localErr == nil {
		cio.printf("Closed %d local Rex app socket(s)\n", localResp.Closed)
	}
	if hubErr != nil {
		return fmt.Errorf("hub revoke-all failed: %w", hubErr)
	}
	cio.printf("Locked all Rex leases (%d revoked)\n", hubResp.Revoked)
	return nil
}

func cmdRexLock(args []string, cio *IO) error {
	fs := flag.NewFlagSet("rex lock", flag.ContinueOnError)
	apiFlag := fs.String("api", "", "lighthouse API URL override")
	allFlag := fs.Bool("all", false, "immediately revoke every active Rex lease and close all local app sockets")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if *allFlag {
		if len(pos) > 0 {
			return errors.New("usage: fleet rex lock --all")
		}
		return cmdRexLockAll(*apiFlag, cio)
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet rex lock <mac|lease_id> | --all")
	}
	target := strings.TrimSpace(pos[0])
	_, _ = callNodeRexUDS(http.MethodPost, "/rex/proxy/close", node.RexLocalProxyCloseReq{
		TargetDevice: target,
		LeaseID:      target,
	}, nil, 5*time.Second)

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

func createStableRexAppSocket(mac string) (sockPath string, err error) {
	target := strings.ToLower(strings.TrimSpace(mac))
	if target == "" || !paths.NamePattern.MatchString(target) {
		return "", fmt.Errorf("invalid target device %q", mac)
	}
	base := filepath.Join(paths.LocalStateRoot(), "fleet-rex")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	sockPath = filepath.Join(base, target+".sock")
	if fi, lErr := os.Lstat(sockPath); lErr == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return "", fmt.Errorf("refusing to overwrite non-socket file %s", sockPath)
		}
		if rmErr := os.Remove(sockPath); rmErr != nil {
			return "", rmErr
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", lErr
	}
	return sockPath, nil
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

func createRexLeaseWithAutoLogin(ctx context.Context, api string, body map[string]any, cio *IO) (rexCreateLeaseResp, map[string]string, error) {
	hdrs := rexAuthHeaders()
	var created rexCreateLeaseResp
	err := client.CallContext(ctx, api, http.MethodPost, "/v1/rex/leases", body, 20*time.Second, hdrs, &created)
	var apiErr *client.APIError
	if err != nil && errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
		cio.info("CLI admin session missing or expired; starting 'fleet auth cli-login'...")
		if loginErr := rexAutoLoginFn(cio); loginErr != nil {
			return rexCreateLeaseResp{}, nil, loginErr
		}
		hdrs = rexAuthHeaders()
		err = client.CallContext(ctx, api, http.MethodPost, "/v1/rex/leases", body, 20*time.Second, hdrs, &created)
	}
	return created, hdrs, err
}

func tryRegisterDaemonRexProxy(mac string, created rexCreateLeaseResp, targetURL *url.URL, noOpen bool, cio *IO) (handled bool, err error) {
	var regInfo node.RexLocalProxyInfo
	dialed, regErr := callNodeRexUDS(http.MethodPost, "/rex/proxy/register", node.RexLocalProxyRegisterReq{
		TargetDevice: mac,
		LeaseID:      created.Lease.ID,
		RexURL:       targetURL.String(),
		Token:        created.Token,
		ExpiresAt:    created.Lease.ExpiresAt,
	}, &regInfo, 5*time.Second)
	if !dialed {
		cio.info("fleet node is not running; falling back to foreground Rex app socket (Ctrl+C revokes lease)")
		return false, nil
	}
	if regErr != nil {
		return false, fmt.Errorf("register daemon-hosted Rex socket: %w", regErr)
	}
	cio.printf("Rex lease %s active for %s (score %d, %s, expires %s)\n", created.Lease.ID, mac, created.Lease.TrustScore, created.Lease.TrustTier, created.Lease.ExpiresAt)
	cio.printf("Socket: unix://%s\n", regInfo.SocketPath)
	cio.printf("Hosted by fleet node. Run 'fleet rex lock %s' or 'fleet rex lock --all' to revoke immediately.\n", mac)
	if !noOpen {
		openRexAppFn()
	}
	return true, nil
}

func openRexLocalSocket(mac string, appMode bool) (sockPath string, cleanup func(), err error) {
	var dir string
	if appMode {
		sockPath, err = createStableRexAppSocket(mac)
		if err != nil {
			return "", nil, err
		}
		return sockPath, func() { _ = os.Remove(sockPath) }, nil
	}
	dir, sockPath, err = createRexSocketDir()
	if err != nil {
		return "", nil, err
	}
	return sockPath, func() { _ = os.RemoveAll(dir) }, nil
}

func cmdRexConnect(args []string, cio *IO) error {
	var fsArgs, rexArgs []string
	if idx := slicesIndex(args, "--"); idx >= 0 {
		fsArgs, rexArgs = args[:idx], args[idx+1:]
	} else {
		fsArgs = args
	}

	fs := flag.NewFlagSet("rex connect", flag.ContinueOnError)
	ttl := fs.Int("ttl", 0, "requested lease TTL in minutes (clamped by trust score and node policy)")
	allowApp := fs.Bool("allow-app", false, "allow /Applications/Rex.app/ to attach via a stable socket hosted by fleet node")
	foreground := fs.Bool("foreground", false, "keep the local proxy running in the foreground and revoke on Ctrl+C")
	noOpen := fs.Bool("no-open", false, "do not bring /Applications/Rex.app to the foreground")
	apiFlag := fs.String("api", "", "lighthouse API URL override")
	pos, err := parseFlagsInterspersed(fs, fsArgs)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet rex connect <mac> [--ttl N] [--allow-app] [--foreground] [--no-open] [-- <rex-args>]")
	}
	mac := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI(strings.TrimSpace(*apiFlag))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	body := map[string]any{"target_device": mac, "auth_mode": "bearer_token"}
	if *ttl > 0 {
		body["ttl_minutes"] = *ttl
	}
	created, hdrs, err := createRexLeaseWithAutoLogin(ctx, api, body, cio)
	if err != nil {
		return err
	}
	revokeOnExit := true
	defer func() {
		if revokeOnExit && created.Lease.ID != "" {
			revCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = client.CallContext(revCtx, api, http.MethodDelete, "/v1/rex/leases/"+url.PathEscape(created.Lease.ID), nil, 5*time.Second, hdrs, nil)
			cancel()
		}
	}()

	targetURL, err := validateRexEndpointURL(cmp.Or(strings.TrimSpace(created.RexURL), api))
	if err != nil {
		return err
	}
	appMode := *allowApp && len(rexArgs) == 0
	if appMode && !*foreground {
		handled, regErr := tryRegisterDaemonRexProxy(mac, created, targetURL, *noOpen, cio)
		if regErr != nil {
			return regErr
		}
		if handled {
			revokeOnExit = false
			return nil
		}
	}
	return runRexForegroundProxy(ctx, mac, appMode, *allowApp, *noOpen, targetURL, created, rexArgs, cio)
}

func runRexForegroundProxy(ctx context.Context, mac string, appMode, allowApp, noOpen bool, targetURL *url.URL, created rexCreateLeaseResp, rexArgs []string, cio *IO) error {
	sockPath, cleanupSock, err := openRexLocalSocket(mac, appMode)
	if err != nil {
		return err
	}
	defer cleanupSock()

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	defer func() { _ = ln.Close() }()

	proxy := &rexLocalProxy{targetURL: targetURL, token: created.Token, allowApp: allowApp}
	proxyCtx, cancelProxy := context.WithCancel(ctx)
	defer cancelProxy()
	go proxy.serve(proxyCtx, ln)

	if appMode {
		cio.printf("Rex lease %s active for %s (score %d, %s)\n", created.Lease.ID, mac, created.Lease.TrustScore, created.Lease.TrustTier)
		cio.printf("Socket: unix://%s\n", sockPath)
		if !noOpen {
			openRexAppFn()
		}
		<-ctx.Done()
		return nil
	}

	cmdArgs := append([]string{"-S", "unix://" + sockPath}, rexArgs...)
	cmd := exec.CommandContext(ctx, "rex", cmdArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = cio.Stdin, cio.Stdout, cio.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch rex: %w", err)
	}
	proxy.childPID.Store(int64(cmd.Process.Pid))
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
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
