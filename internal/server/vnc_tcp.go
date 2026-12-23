package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	vncTCPPortMin     = 5901
	vncTCPPortMax     = 5999
	vncTCPDialTimeout = 10 * time.Second
)

type vncEndpointInfo struct {
	VNCURL  string `json:"vnc_url"`
	VNCAddr string `json:"vnc_addr"`
	VNCPort int    `json:"vnc_port"`
}

func preferredVNCTCPPort(targetIP string) int {
	ip := net.ParseIP(strings.TrimSpace(targetIP)).To4()
	if ip == nil {
		return vncTCPPortMin
	}
	last := int(ip[3])
	if last >= 1 && last <= (vncTCPPortMax-5900) {
		return 5900 + last
	}
	return vncTCPPortMin
}

func localHasIP(targetIP string) bool {
	want := net.ParseIP(strings.TrimSpace(targetIP))
	if want == nil {
		return false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if ok && ipNet.IP.Equal(want) {
			return true
		}
	}
	return false
}

func (h *RexHub) resolveVNCTCPBindHost() string {
	if override := strings.TrimSpace(h.vncTCPBindHost); override != "" {
		return override
	}
	if localHasIP(paths.LighthouseIP) {
		return paths.LighthouseIP
	}
	return ""
}

func listenVNCTCP(bindHost string, preferred int) (net.Listener, int, error) {
	candidates := make([]int, 0, vncTCPPortMax-vncTCPPortMin+1)
	if preferred >= vncTCPPortMin && preferred <= vncTCPPortMax {
		candidates = append(candidates, preferred)
	}
	for p := vncTCPPortMin; p <= vncTCPPortMax; p++ {
		if p != preferred {
			candidates = append(candidates, p)
		}
	}
	var lastErr error
	for _, p := range candidates {
		ln, err := net.Listen("tcp", net.JoinHostPort(bindHost, strconv.Itoa(p)))
		if err == nil {
			return ln, p, nil
		}
		lastErr = err
	}
	return nil, 0, fmt.Errorf("no free VNC TCP proxy port in %d-%d: %w", vncTCPPortMin, vncTCPPortMax, lastErr)
}

func (h *RexHub) vncDisplayHost(target *registry.Device, bindHost string) string {
	if h.fleet != nil {
		if tlsCfg, err := h.fleet.TLSConfig(); err == nil && tlsCfg != nil && tlsCfg.Domain != "" && tlsCfg.PrivateDNS {
			return "vnc-" + strings.ToLower(strings.TrimSpace(target.Name)) + "." + strings.TrimSuffix(strings.TrimSpace(tlsCfg.Domain), ".")
		}
	}
	return bindHost
}

func (h *RexHub) startVNCTCPListener(active *activeRexLease, target *registry.Device) (vncEndpointInfo, bool) {
	if active == nil || target == nil || strings.TrimSpace(active.lease.CallerIP) == "" {
		return vncEndpointInfo{}, false
	}
	bindHost := h.resolveVNCTCPBindHost()
	if bindHost == "" {
		return vncEndpointInfo{}, false
	}
	ln, port, err := listenVNCTCP(bindHost, preferredVNCTCPPort(target.IP))
	if err != nil {
		return vncEndpointInfo{}, false
	}
	displayHost := h.vncDisplayHost(target, bindHost)
	addr := net.JoinHostPort(displayHost, strconv.Itoa(port))
	info := vncEndpointInfo{
		VNCURL:  "vnc://" + addr,
		VNCAddr: addr,
		VNCPort: port,
	}

	active.mu.Lock()
	if active.closed {
		active.mu.Unlock()
		_ = ln.Close()
		return vncEndpointInfo{}, false
	}
	prev := active.vncListener
	active.vncListener = ln
	active.vncURL = info.VNCURL
	active.vncAddr = info.VNCAddr
	active.vncPort = info.VNCPort
	active.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	go h.serveVNCTCPListener(active, ln)
	return info, true
}

func (h *RexHub) serveVNCTCPListener(active *activeRexLease, ln net.Listener) {
	for {
		tcpConn, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handleVNCTCPConn(active, tcpConn)
	}
}

func (h *RexHub) authorizeVNCTCPConn(active *activeRexLease, tcpConn net.Conn) bool {
	remoteIP, _, err := net.SplitHostPort(tcpConn.RemoteAddr().String())
	if err != nil || remoteIP == "" {
		return false
	}
	now := h.now()
	active.mu.Lock()
	closed := active.closed
	exp := active.expiresAt
	last := active.lastActivity
	idle := active.idleTimeout
	active.mu.Unlock()
	if closed || !strings.EqualFold(active.lease.Service, vncServiceName) {
		return false
	}
	if !now.Before(exp) {
		go h.revokeLease(active.lease.ID, "expired", "vnc.lease_expired")
		return false
	}
	if idle > 0 && now.Sub(last) > idle {
		go h.revokeLease(active.lease.ID, "idle_timeout", "vnc.lease_expired")
		return false
	}
	return remoteIP == strings.TrimSpace(active.lease.CallerIP)
}

func (h *RexHub) handleVNCTCPConn(active *activeRexLease, tcpConn net.Conn) {
	defer func() { _ = tcpConn.Close() }()
	if !h.authorizeVNCTCPConn(active, tcpConn) {
		return
	}
	dialCtx, cancel := context.WithTimeout(context.Background(), vncTCPDialTimeout)
	stream, err := h.openTargetStreamContext(dialCtx, active)
	cancel()
	if err != nil {
		return
	}
	if !active.attachConn(stream) {
		_ = stream.Close()
		return
	}
	defer func() {
		active.detachConn(stream)
		_ = stream.Close()
	}()
	if !active.attachConn(tcpConn) {
		return
	}
	defer active.detachConn(tcpConn)

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(tcpConn, stream)
		done <- struct{}{}
	}()
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, rErr := tcpConn.Read(buf)
			if n > 0 {
				h.touchActivity(active)
				if _, wErr := stream.Write(buf[:n]); wErr != nil {
					break
				}
			}
			if rErr != nil {
				break
			}
		}
		done <- struct{}{}
	}()
	<-done
}

func (h *RexHub) vncEndpointsSnapshot() map[string]vncEndpointInfo {
	h.mu.Lock()
	list := make([]*activeRexLease, 0, len(h.leases))
	for _, a := range h.leases {
		if strings.EqualFold(a.lease.Service, vncServiceName) {
			list = append(list, a)
		}
	}
	h.mu.Unlock()

	out := make(map[string]vncEndpointInfo)
	for _, a := range list {
		a.mu.Lock()
		if !a.closed && a.vncURL != "" {
			out[a.lease.ID] = vncEndpointInfo{
				VNCURL:  a.vncURL,
				VNCAddr: a.vncAddr,
				VNCPort: a.vncPort,
			}
		}
		a.mu.Unlock()
	}
	return out
}
