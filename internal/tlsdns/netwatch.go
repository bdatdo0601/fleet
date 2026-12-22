package tlsdns

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"
)

const netWatchInterval = 2 * time.Second

func parseExplicitBindAddr(addr string) (netip.Addr, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid bind address %q: %w", addr, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid bind IP %q: %w", host, err)
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() {
		return netip.Addr{}, fmt.Errorf("refusing wildcard bind address %q", addr)
	}
	if _, err := net.LookupPort("tcp", portStr); err != nil {
		return netip.Addr{}, fmt.Errorf("invalid bind port %q: %w", portStr, err)
	}
	return ip, nil
}

// hasInterfaceAddr reports whether ip is currently assigned to any local network interface.
func hasInterfaceAddr(target netip.Addr) bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			default:
				continue
			}
			parsed, ok := netip.AddrFromSlice(ip)
			if ok && parsed.Unmap() == target {
				return true
			}
		}
	}
	return false
}

// WatchAddr continuously watches addr's IP across network interfaces (every interval, default 2s).
// It invokes onBind when addr becomes bindable and onLost when the interface IP disappears.
// Wildcard addresses (0.0.0.0, ::) are always rejected.
func WatchAddr(
	ctx context.Context,
	addr string,
	interval time.Duration,
	hasAddrFn func(netip.Addr) bool,
	onBind func() bool,
	onLost func(),
) error {
	ip, err := parseExplicitBindAddr(addr)
	if err != nil {
		return err
	}
	if interval <= 0 {
		interval = netWatchInterval
	}
	if hasAddrFn == nil {
		hasAddrFn = hasInterfaceAddr
	}
	bound := false
	reconcile := func() {
		present := hasAddrFn(ip)
		switch {
		case present && !bound:
			if onBind != nil && onBind() {
				bound = true
			}
		case !present && bound:
			bound = false
			if onLost != nil {
				onLost()
			}
		}
	}

	reconcile()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if bound && onLost != nil {
				onLost()
			}
			return nil
		case <-ticker.C:
			reconcile()
		}
	}
}

// BindAndWatchTCP binds addr (never 0.0.0.0) immediately if present, monitors net.Interfaces()
// every 2s, closes stale listeners if the IP disappears (e.g. Nebula restart), and rebinds when it returns.
func BindAndWatchTCP(
	ctx context.Context,
	addr string,
	onListen func(context.Context, net.Listener),
	logf func(string, ...any),
) error {
	if _, err := parseExplicitBindAddr(addr); err != nil {
		return err
	}
	var (
		mu       sync.Mutex
		ln       net.Listener
		cancelLN context.CancelFunc
	)
	closeCurrent := func() {
		mu.Lock()
		c := cancelLN
		l := ln
		cancelLN = nil
		ln = nil
		mu.Unlock()
		if c != nil {
			c()
		}
		if l != nil {
			_ = l.Close()
		}
	}
	return WatchAddr(ctx, addr, netWatchInterval, nil, func() bool {
		l, err := net.Listen("tcp4", addr)
		if err != nil {
			if logf != nil {
				logf("netwatch waiting for TCP %s (%v)", addr, err)
			}
			return false
		}
		lCtx, lCancel := context.WithCancel(ctx)
		mu.Lock()
		ln = l
		cancelLN = lCancel
		mu.Unlock()
		if logf != nil {
			logf("netwatch bound TCP %s", l.Addr().String())
		}
		if onListen != nil {
			go onListen(lCtx, l)
		}
		return true
	}, func() {
		if logf != nil {
			logf("netwatch lost TCP %s; closing stale listener", addr)
		}
		closeCurrent()
	})
}

// BindAndWatchDNS binds a UDP+TCP DNS pair on host:port (never 0.0.0.0), monitors net.Interfaces()
// every 2s, closes stale sockets on Nebula restart, and rebinds automatically when host returns.
func BindAndWatchDNS(
	ctx context.Context,
	host string,
	port int,
	onBind func(context.Context, net.PacketConn, net.Listener),
	logf func(string, ...any),
) error {
	addr := fmt.Sprintf("%s:%d", host, port)
	if _, err := parseExplicitBindAddr(addr); err != nil {
		return err
	}
	var (
		mu     sync.Mutex
		pc     net.PacketConn
		ln     net.Listener
		cancel context.CancelFunc
	)
	closeCurrent := func() {
		mu.Lock()
		c := cancel
		p := pc
		l := ln
		cancel = nil
		pc = nil
		ln = nil
		mu.Unlock()
		if c != nil {
			c()
		}
		if p != nil {
			_ = p.Close()
		}
		if l != nil {
			_ = l.Close()
		}
	}
	return WatchAddr(ctx, addr, netWatchInterval, nil, func() bool {
		p, l, err := bindDNSAddr(host, port)
		if err != nil {
			if logf != nil {
				logf("fleet dns waiting for %s (%v)", addr, err)
			}
			return false
		}
		bCtx, bCancel := context.WithCancel(ctx)
		mu.Lock()
		pc = p
		ln = l
		cancel = bCancel
		mu.Unlock()
		if logf != nil {
			logf("fleet dns listening on %s (udp+tcp)", l.Addr().String())
		}
		if onBind != nil {
			onBind(bCtx, p, l)
		}
		return true
	}, func() {
		if logf != nil {
			logf("fleet dns lost %s; closing stale listeners", addr)
		}
		closeCurrent()
	})
}
