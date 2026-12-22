package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
	"github.com/bdatdo0601/fleet/internal/ws"
)

var openVNCAppFn = func(vncURL string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", vncURL).Start()
	}
}

type vncCreateLeaseResp struct {
	Lease  registry.RexLease `json:"lease"`
	Token  string            `json:"token"`
	WSPath string            `json:"ws_path"`
}

func cmdVNC(args []string, cio *IO) error {
	if len(args) == 0 {
		return errors.New("usage: fleet vnc connect|ls|lock|lockdown|harden-firewall")
	}
	switch args[0] {
	case "connect":
		return cmdVNCConnect(args[1:], cio)
	case "ls":
		return cmdVNCLS(args[1:], cio)
	case "lock":
		return cmdVNCLock(args[1:], cio)
	case "lockdown":
		return cmdRexLockAll("", cio)
	case "harden-firewall":
		return cmdVNCHardenFirewall(args[1:], cio)
	default:
		return fmt.Errorf("unknown vnc subcommand %q (expected connect|ls|lock|lockdown|harden-firewall)", args[0])
	}
}

func cmdVNCAgent(args []string, cio *IO) error {
	fs := flag.NewFlagSet("vnc-agent", flag.ContinueOnError)
	vncAddr := fs.String("vnc-addr", "127.0.0.1:5900", "loopback VNC server address")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	cfg, err := client.LoadNode()
	if err != nil {
		return err
	}
	adminTok := strings.TrimSpace(os.Getenv("FLEET_ADMIN_TOKEN"))
	if adminTok == "" && strings.HasPrefix(cfg.API, "http://127.0.0.1") {
		if raw, rErr := os.ReadFile(paths.AdminTokenPath(cfg.StateDir)); rErr == nil {
			adminTok = strings.TrimSpace(string(raw))
		}
	}
	agent, err := node.NewVNCAgent(node.VNCAgentOpts{
		Device:     cfg.Name,
		APIURL:     cfg.API,
		VNCAddr:    strings.TrimSpace(*vncAddr),
		AdminToken: adminTok,
		Stderr:     cio.Stderr,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return agent.Run(ctx)
}

func vncWSURL(api, wsPath string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(api))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported API scheme %q", u.Scheme)
	}
	rel, err := url.Parse(strings.TrimSpace(wsPath))
	if err != nil {
		return "", err
	}
	u.Path = rel.Path
	u.RawQuery = rel.RawQuery
	return u.String(), nil
}

func cmdVNCConnect(args []string, cio *IO) error {
	fs := flag.NewFlagSet("vnc connect", flag.ContinueOnError)
	ttl := fs.Int("ttl", 0, "requested lease duration in minutes")
	noOpen := fs.Bool("no-open", false, "do not launch Screen Sharing automatically")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet vnc connect <mac> [--ttl MINUTES] [--no-open]")
	}
	mac := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	body := map[string]any{"target_device": mac}
	if *ttl > 0 {
		body["ttl_minutes"] = *ttl
	}
	created, hdrs, err := postLeaseWithAutoLogin[vncCreateLeaseResp](ctx, api, "/v1/vnc/leases", body, cio)
	if err != nil {
		return err
	}
	wsTarget, err := vncWSURL(api, created.WSPath)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() {
		_ = ln.Close()
		_ = client.CallContext(context.Background(), api, http.MethodDelete, "/v1/vnc/leases/"+url.PathEscape(created.Lease.ID), nil, 10*time.Second, hdrs, nil)
	}()

	var expTime time.Time
	if parsed, pErr := time.Parse(time.RFC3339, created.Lease.ExpiresAt); pErr == nil {
		expTime = parsed
	}
	if !expTime.IsZero() {
		d := max(time.Until(expTime), 0)
		var expCancel context.CancelFunc
		ctx, expCancel = context.WithTimeout(ctx, d)
		defer expCancel()
	}

	wsHdrs := map[string]string{
		"Authorization": "Bearer " + created.Token,
	}
	maps.Copy(wsHdrs, hdrs)

	vncURL := "vnc://" + ln.Addr().String()
	cio.printf("VNC lease %s active for %s (score %d, %s, expires %s)\n", created.Lease.ID, mac, created.Lease.TrustScore, created.Lease.TrustTier, created.Lease.ExpiresAt)
	cio.printf("Screen Sharing: %s (press Ctrl+C to disconnect and revoke lease)\n", vncURL)
	if !*noOpen {
		openVNCAppFn(vncURL)
	}

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, aErr := ln.Accept()
		if aErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return aErr
		}
		go bridgeVNCClientConn(ctx, c, wsTarget, wsHdrs, cio.Stderr)
	}
}

func bridgeVNCClientConn(ctx context.Context, tcpConn net.Conn, wsTarget string, wsHdrs map[string]string, stderr io.Writer) {
	defer func() { _ = tcpConn.Close() }()
	bc, err := ws.DialBinaryWithHeaders(ctx, wsTarget, nil, wsHdrs, 10*time.Second)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fleet vnc: upstream connect failed: %v\n", err)
		return
	}
	defer func() { _ = bc.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(bc, tcpConn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(tcpConn, bc); done <- struct{}{} }()
	<-done
}

func cmdVNCLS(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("vnc ls", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res struct {
		Leases       []registry.RexLease `json:"leases"`
		OnlineAgents []string            `json:"online_agents"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/vnc/leases", nil, 15*time.Second, rexAuthHeaders(), &res); err != nil {
		return err
	}
	if len(res.OnlineAgents) > 0 {
		cio.printf("Online VNC agents: %s\n", strings.Join(res.OnlineAgents, ", "))
	} else {
		cio.printf("Online VNC agents: none\n")
	}
	if len(res.Leases) == 0 {
		cio.printf("No active VNC leases.\n")
		return nil
	}
	cio.printf("%-24s %-12s %-12s %-14s %-6s %s\n", "LEASE ID", "TARGET", "CALLER", "AUTH", "SCORE", "EXPIRES")
	for _, l := range res.Leases {
		cio.printf("%-24s %-12s %-12s %-14s %-6d %s\n", l.ID, l.TargetDevice, l.CallerDevice, l.AuthMode, l.TrustScore, l.ExpiresAt)
	}
	return nil
}

func cmdVNCLock(args []string, cio *IO) error {
	fs := flag.NewFlagSet("vnc lock", flag.ContinueOnError)
	all := fs.Bool("all", false, "revoke every active Rex and VNC lease fleet-wide")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if *all {
		if len(pos) > 0 {
			return errors.New("usage: fleet vnc lock --all")
		}
		return cmdRexLockAll("", cio)
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet vnc lock <mac-or-lease-id> | --all")
	}
	target := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	hdrs := rexAuthHeaders()
	var res struct {
		Leases []registry.RexLease `json:"leases"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/vnc/leases", nil, 15*time.Second, hdrs, &res); err != nil {
		return err
	}
	revoked := 0
	for _, l := range res.Leases {
		if l.ID == target || strings.EqualFold(l.TargetDevice, target) {
			if dErr := client.Call(api, http.MethodDelete, "/v1/vnc/leases/"+url.PathEscape(l.ID), nil, 15*time.Second, hdrs, nil); dErr == nil {
				revoked++
			}
		}
	}
	if revoked == 0 {
		if dErr := client.Call(api, http.MethodDelete, "/v1/vnc/leases/"+url.PathEscape(target), nil, 15*time.Second, hdrs, nil); dErr != nil {
			return dErr
		}
		revoked = 1
	}
	cio.printf("Locked %d VNC lease(s).\n", revoked)
	return nil
}

func cmdVNCHardenFirewall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("vnc harden-firewall", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "print pf rule without modifying /etc/pf.conf")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	rule, err := system.InstallVNCFirewallAnchor(*dryRun)
	if err != nil {
		return err
	}
	if *dryRun {
		cio.printf("[dry-run] %s:\n%s", system.VNCAnchorPath, rule)
		return nil
	}
	cio.printf("Installed and loaded %s blocking non-loopback TCP 5900.\n", system.VNCAnchorPath)
	return nil
}
