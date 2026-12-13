package tlsdns

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type trackedEdgeConn struct {
	cancel context.CancelFunc
	conn   net.Conn
}

type edgeConnTracker struct {
	mu      sync.Mutex
	nextID  uint64
	byIP    map[string]map[uint64]*trackedEdgeConn
	lastRev uint64
}

func newEdgeConnTracker() *edgeConnTracker {
	return &edgeConnTracker{
		byIP: make(map[string]map[uint64]*trackedEdgeConn),
	}
}

func (t *edgeConnTracker) register(peerIP string, cancel context.CancelFunc) (uint64, func()) {
	if t == nil {
		return 0, func() {}
	}
	t.mu.Lock()
	t.nextID++
	id := t.nextID
	m := t.byIP[peerIP]
	if m == nil {
		m = make(map[uint64]*trackedEdgeConn)
		t.byIP[peerIP] = m
	}
	m[id] = &trackedEdgeConn{cancel: cancel}
	t.mu.Unlock()
	return id, func() {
		t.mu.Lock()
		if cur := t.byIP[peerIP]; cur != nil {
			delete(cur, id)
			if len(cur) == 0 {
				delete(t.byIP, peerIP)
			}
		}
		t.mu.Unlock()
	}
}

func (t *edgeConnTracker) attachConn(peerIP string, id uint64, c net.Conn) {
	if t == nil || id == 0 || c == nil {
		return
	}
	t.mu.Lock()
	if cur := t.byIP[peerIP]; cur != nil {
		if entry := cur[id]; entry != nil {
			entry.conn = c
		}
	}
	t.mu.Unlock()
}

func isLoopbackIPString(raw string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	return err == nil && addr.Unmap().IsLoopback()
}

func (t *edgeConnTracker) RevokePeerIP(peerIP string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	entries := t.byIP[peerIP]
	delete(t.byIP, peerIP)
	t.mu.Unlock()
	for _, e := range entries {
		if e.cancel != nil {
			e.cancel()
		}
		if e.conn != nil {
			_ = e.conn.Close()
		}
	}
}

func (t *edgeConnTracker) ApplySnapshot(snap DNSSnapshot) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if snap.RevocationEpoch > t.lastRev {
		t.lastRev = snap.RevocationEpoch
	}
	var toDrop []*trackedEdgeConn
	if len(snap.ActiveDevices) > 0 {
		for ip, entries := range t.byIP {
			if isLoopbackIPString(ip) {
				continue
			}
			if _, ok := snap.ActiveDevices[ip]; !ok {
				for _, e := range entries {
					toDrop = append(toDrop, e)
				}
				delete(t.byIP, ip)
			}
		}
	}
	t.mu.Unlock()
	for _, e := range toDrop {
		if e.cancel != nil {
			e.cancel()
		}
		if e.conn != nil {
			_ = e.conn.Close()
		}
	}
}

type trackableResponseWriter struct {
	http.ResponseWriter
	tracker *edgeConnTracker
	peerIP  string
	connID  uint64
}

func (w *trackableResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *trackableResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *trackableResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacking not supported")
	}
	conn, rw, err := hj.Hijack()
	if err == nil && conn != nil {
		w.tracker.attachConn(w.peerIP, w.connID, conn)
	}
	return conn, rw, err
}

func (p *cachedRecordProvider) runEdgeEventsOnce(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.eventsEndpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if tok := p.loadToken(); tok != "" {
		req.Header.Set(HeaderEdgeToken, tok)
		req.Header.Set(HeaderClientIP, "127.0.0.1")
	}
	if p.loadAdminToken != nil {
		if adminTok := p.loadAdminToken(); adminTok != "" {
			req.Header.Set("X-Fleet-Admin-Token", adminTok)
		}
	}
	streamClient := &http.Client{}
	defer streamClient.CloseIdleConnections()
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return io.EOF
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		var snap DNSSnapshot
		if json.Unmarshal([]byte(payload), &snap) == nil {
			_, _ = p.finishRefresh(snap, nil)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

// StartEdgeEventsLoop streams live device/revocation updates from `fleet serve` until ctx is canceled.
func (p *cachedRecordProvider) StartEdgeEventsLoop(ctx context.Context) {
	if p == nil || strings.TrimSpace(p.eventsEndpoint) == "" {
		return
	}
	fails := 0
	for {
		if ctx.Err() != nil {
			return
		}
		if err := p.runEdgeEventsOnce(ctx); err != nil && ctx.Err() == nil {
			fails++
		} else {
			fails = 0
		}
		wait := dnsBackoffDuration(fails)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
