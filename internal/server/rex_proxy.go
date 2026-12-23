package server

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

// IsRexSubdomain reports whether host matches strictly single-label rex-<device>.<domain>.
func IsRexSubdomain(host, domain string) (targetDevice string, ok bool) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostWithoutPort(host))), ".")
	d := strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
	if h == "" || d == "" {
		return "", false
	}
	suffix := "." + d
	if !strings.HasSuffix(h, suffix) {
		return "", false
	}
	label := strings.TrimSuffix(h, suffix)
	if strings.Contains(label, ".") || !strings.HasPrefix(label, "rex-") {
		return "", false
	}
	dev := strings.TrimPrefix(label, "rex-")
	if dev == "" || !paths.NamePattern.MatchString(dev) {
		return "", false
	}
	return dev, true
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r == nil {
		return false
	}
	connHdr := strings.ToLower(r.Header.Get("Connection"))
	upgHdr := strings.ToLower(r.Header.Get("Upgrade"))
	return strings.Contains(connHdr, "upgrade") && strings.Contains(upgHdr, "websocket")
}

func bearerTokenFromHeader(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func (h *RexHub) matchLease(targetDevice, peerIP, bearerToken string, now time.Time) (*activeRexLease, string) {
	targetKey := strings.ToLower(strings.TrimSpace(targetDevice))
	h.mu.Lock()
	targetLeases := h.byTarget[targetKey]
	candidates := make([]*activeRexLease, 0, len(targetLeases))
	for _, a := range targetLeases {
		candidates = append(candidates, a)
	}
	h.mu.Unlock()

	if len(candidates) == 0 {
		return nil, "rex lease locked"
	}
	tokHash := ""
	if bearerToken != "" {
		tokHash = hashRexToken(bearerToken)
	}
	expiredSeen := false
	for _, a := range candidates {
		a.mu.Lock()
		closed := a.closed
		exp := a.expiresAt
		last := a.lastActivity
		idle := a.idleTimeout
		a.mu.Unlock()
		if closed {
			continue
		}
		if a.lease.Service != "" && !strings.EqualFold(a.lease.Service, "rex") {
			continue
		}
		if !now.Before(exp) {
			go h.revokeLease(a.lease.ID, "expired", "rex.lease_expired")
			expiredSeen = true
			continue
		}
		if idle > 0 && now.Sub(last) > idle {
			go h.revokeLease(a.lease.ID, "idle_timeout", "rex.lease_expired")
			expiredSeen = true
			continue
		}
		if peerIP != "" && a.lease.CallerIP != "" && a.lease.CallerIP != peerIP {
			continue
		}
		if a.lease.AuthMode == rexAuthModeBearer {
			if tokHash == "" || len(tokHash) != len(a.lease.TokenHash) ||
				subtle.ConstantTimeCompare([]byte(tokHash), []byte(a.lease.TokenHash)) != 1 {
				continue
			}
		}
		return a, ""
	}
	if expiredSeen {
		return nil, "rex lease expired"
	}
	return nil, "rex lease locked"
}

func (h *RexHub) touchActivity(a *activeRexLease) {
	now := h.now()
	a.mu.Lock()
	shouldPersist := now.Sub(a.lastActivity) >= 15*time.Second
	a.lastActivity = now
	a.mu.Unlock()
	if shouldPersist && h.fleet != nil && h.fleet.Registry != nil {
		_ = h.fleet.Registry.TouchRexLease(a.lease.ID, now.Format("2006-01-02T15:04:05+00:00"))
	}
}

func (h *RexHub) openTargetStream(r *http.Request, a *activeRexLease) (net.Conn, error) {
	return h.openTargetStreamContext(r.Context(), a)
}

func (h *RexHub) openTargetStreamContext(ctx context.Context, a *activeRexLease) (net.Conn, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, errors.New("rex lease closed")
	}
	if a.session != nil && !a.session.IsClosed() {
		sess := a.session
		a.mu.Unlock()
		return sess.OpenStream()
	}
	if a.readyClosed {
		a.session = nil
		a.tunnelReady = make(chan struct{})
		a.readyClosed = false
	}
	readyCh := a.tunnelReady
	a.mu.Unlock()

	go func() {
		_ = h.reopenLeaseTunnel(a)
	}()

	timeout := h.tunnelAcceptTimeout
	if timeout <= 0 {
		timeout = rexDefaultTunnelTimeout
	}
	t := time.NewTimer(timeout)
	select {
	case <-readyCh:
		t.Stop()
	case <-t.C:
		return nil, errors.New("target rex tunnel not ready")
	case <-ctx.Done():
		t.Stop()
		return nil, ctx.Err()
	}
	a.mu.Lock()
	sess := a.session
	closed := a.closed
	a.mu.Unlock()
	if closed || sess == nil || sess.IsClosed() {
		return nil, errors.New("rex lease closed")
	}
	return sess.OpenStream()
}

// HandleRexHost enforces CSWSH blocking, active lease validation, and proxies HTTP/WS over yamux.
func (h *RexHub) HandleRexHost(w http.ResponseWriter, r *http.Request, peerIP, targetDevice string) {
	// Mandatory CSWSH defense: block browser-originated requests.
	if strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")) != "" {
		if h != nil {
			h.emitEvent("rex.request_denied", "warn", targetDevice, "Rex request denied on "+targetDevice+" (browser-originated)", map[string]any{
				"host":           r.Host,
				"peer_ip":        peerIP,
				"reason":         "browser_originated",
				"origin":         r.Header.Get("Origin"),
				"sec_fetch_site": r.Header.Get("Sec-Fetch-Site"),
				"sec_fetch_mode": r.Header.Get("Sec-Fetch-Mode"),
				"user_agent":     r.Header.Get("User-Agent"),
			})
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "browser-originated requests are blocked for rex"})
		return
	}
	if h == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "rex lease locked"})
		return
	}
	lease, denyReason := h.matchLease(targetDevice, peerIP, bearerTokenFromHeader(r), h.now())
	if lease == nil {
		h.emitEvent("rex.request_denied", "warn", targetDevice, "Rex request denied on "+targetDevice+" ("+denyReason+")", map[string]any{
			"host":           r.Host,
			"peer_ip":        peerIP,
			"reason":         denyReason,
			"origin":         r.Header.Get("Origin"),
			"sec_fetch_site": r.Header.Get("Sec-Fetch-Site"),
			"sec_fetch_mode": r.Header.Get("Sec-Fetch-Mode"),
			"user_agent":     r.Header.Get("User-Agent"),
		})
		writeJSON(w, http.StatusForbidden, map[string]string{"error": denyReason})
		return
	}
	stream, err := h.openTargetStream(r, lease)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if !lease.attachConn(stream) {
		_ = stream.Close()
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "rex lease locked"})
		return
	}
	defer func() {
		lease.detachConn(stream)
		_ = stream.Close()
	}()

	if isWebSocketUpgrade(r) {
		h.proxyRexWebSocket(w, r, lease, stream)
		return
	}
	h.touchActivity(lease)
	h.proxyRexHTTP(w, r, stream)
}

func (h *RexHub) proxyRexHTTP(w http.ResponseWriter, r *http.Request, stream net.Conn) {
	outReq := r.Clone(r.Context())
	outReq.Header = r.Header.Clone()
	stripHubProxyHeaders(outReq.Header)
	outReq.Close = true
	if err := outReq.Write(stream); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream write failed"})
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(stream), outReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream read failed"})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (h *RexHub) proxyRexWebSocket(w http.ResponseWriter, r *http.Request, lease *activeRexLease, stream net.Conn) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hijacking unsupported"})
		return
	}
	outReq := r.Clone(r.Context())
	outReq.Header = r.Header.Clone()
	stripHubProxyHeaders(outReq.Header)
	if err := outReq.Write(stream); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream upgrade write failed"})
		return
	}
	upReader := bufio.NewReader(stream)
	resp, err := http.ReadResponse(upReader, outReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream upgrade read failed"})
		return
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer func() { _ = resp.Body.Close() }()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	clientConn, clientRW, err := hj.Hijack()
	if err != nil {
		return
	}
	if !lease.attachConn(clientConn) {
		_ = clientConn.Close()
		return
	}
	defer func() {
		lease.detachConn(clientConn)
		_ = clientConn.Close()
	}()
	if err := resp.Write(clientConn); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(clientConn, upReader)
		done <- struct{}{}
	}()
	go func() {
		copyWSClientWithIdle(stream, clientRW.Reader, func() {
			h.touchActivity(lease)
		})
		done <- struct{}{}
	}()
	<-done
}

const (
	wsStB0 = iota
	wsStB1
	wsStLen16
	wsStLen64
	wsStMask
	wsStPayload
)

type wsFrameParser struct {
	state       int
	opcode      byte
	masked      bool
	extNeed     int
	extBuf      [8]byte
	extPos      int
	payloadRem  uint64
	onDataFrame func()
}

func (p *wsFrameParser) finishHeader() {
	if p.opcode <= 2 && p.onDataFrame != nil {
		p.onDataFrame()
	}
	if p.payloadRem > 0 {
		p.state = wsStPayload
	} else {
		p.state = wsStB0
	}
}

func (p *wsFrameParser) advance(b byte) {
	switch p.state {
	case wsStB0:
		p.opcode = b & 0x0f
		p.state = wsStB1
	case wsStB1:
		p.masked = (b & 0x80) != 0
		len7 := b & 0x7f
		p.extPos = 0
		switch len7 {
		case 126:
			p.extNeed = 2
			p.state = wsStLen16
		case 127:
			p.extNeed = 8
			p.state = wsStLen64
		default:
			p.payloadRem = uint64(len7)
			if p.masked {
				p.extNeed = 4
				p.state = wsStMask
			} else {
				p.finishHeader()
			}
		}
	case wsStLen16, wsStLen64:
		p.extBuf[p.extPos] = b
		p.extPos++
		if p.extPos < p.extNeed {
			return
		}
		if p.state == wsStLen16 {
			p.payloadRem = uint64(binary.BigEndian.Uint16(p.extBuf[:2]))
		} else {
			p.payloadRem = binary.BigEndian.Uint64(p.extBuf[:8])
		}
		if p.masked {
			p.extPos = 0
			p.extNeed = 4
			p.state = wsStMask
		} else {
			p.finishHeader()
		}
	case wsStMask:
		p.extPos++
		if p.extPos == p.extNeed {
			p.finishHeader()
		}
	}
}

// copyWSClientWithIdle forwards raw client->server WebSocket bytes verbatim (preserving permessage-deflate)
// while parsing uncompressed RFC 6455 frame headers to invoke onDataFrame only on text(1)/binary(2)/continuation(0).
func copyWSClientWithIdle(dst io.Writer, src io.Reader, onDataFrame func()) {
	parser := wsFrameParser{onDataFrame: onDataFrame}
	buf := make([]byte, 16*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			for i := 0; i < len(chunk); {
				if parser.state == wsStPayload {
					avail := uint64(len(chunk) - i)
					if avail >= parser.payloadRem {
						i += int(parser.payloadRem)
						parser.payloadRem = 0
						parser.state = wsStB0
					} else {
						parser.payloadRem -= avail
						i = len(chunk)
					}
					continue
				}
				parser.advance(chunk[i])
				i++
			}
			if _, wErr := dst.Write(chunk); wErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func handleNodeRexTunnel(hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		if hub == nil {
			return &core.FleetError{Msg: "rex hub unavailable", Status: http.StatusServiceUnavailable}
		}
		leaseID := strings.TrimSpace(r.URL.Query().Get("lease_id"))
		if leaseID == "" {
			return &core.FleetError{Msg: "missing lease_id", Status: http.StatusBadRequest}
		}
		hub.mu.Lock()
		active := hub.leases[leaseID]
		hub.mu.Unlock()
		if active == nil {
			return &core.FleetError{Msg: "rex lease not found or expired", Status: http.StatusForbidden}
		}
		if caller == nil || !strings.EqualFold(active.lease.TargetDevice, caller.Name) {
			return &core.FleetError{Msg: "lease target mismatch", Status: http.StatusForbidden}
		}
		if !isWebSocketUpgrade(r) {
			return &core.FleetError{Msg: "websocket upgrade required", Status: http.StatusBadRequest}
		}
		key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
		if key == "" {
			return &core.FleetError{Msg: "missing Sec-WebSocket-Key", Status: http.StatusBadRequest}
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			return &core.FleetError{Msg: "hijacking unsupported", Status: http.StatusInternalServerError}
		}
		rawConn, rw, err := hj.Hijack()
		if err != nil {
			return err
		}
		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + ws.AcceptHash(key) + "\r\n\r\n"
		if _, writeErr := io.WriteString(rawConn, resp); writeErr != nil {
			_ = rawConn.Close()
			return nil //nolint:nilerr // connection is already hijacked; cannot write HTTP error response
		}
		wsConn := newWSBinaryConn(rawConn, rw.Reader, true)
		yCfg := yamux.DefaultConfig()
		yCfg.LogOutput = io.Discard
		sess, yErr := yamux.Server(wsConn, yCfg)
		if yErr != nil {
			_ = wsConn.Close()
			return nil //nolint:nilerr // connection is already hijacked; cannot write HTTP error response
		}
		active.mu.Lock()
		if active.closed {
			active.mu.Unlock()
			_ = sess.Close()
			return nil
		}
		old := active.session
		active.session = sess
		active.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
		active.markTunnelReady()
		<-sess.CloseChan()
		active.mu.Lock()
		if active.session == sess {
			active.session = nil
		}
		active.mu.Unlock()
		return nil
	}
}

// wsBinaryConn adapts an upgraded RFC 6455 connection into a net.Conn carrying binary frames.
type wsBinaryConn struct {
	conn       net.Conn
	br         *bufio.Reader
	serverMode bool
	writeMu    sync.Mutex
	readMu     sync.Mutex
	rem        uint64
	mask       [4]byte
	masked     bool
	maskIdx    int
}

func newWSBinaryConn(conn net.Conn, br *bufio.Reader, serverMode bool) *wsBinaryConn {
	return &wsBinaryConn{conn: conn, br: br, serverMode: serverMode}
}

func (c *wsBinaryConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for c.rem == 0 {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, err
		}
		opcode := hdr[0] & 0x0f
		c.masked = (hdr[1] & 0x80) != 0
		l := uint64(hdr[1] & 0x7f)
		switch l {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, err
			}
			l = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return 0, err
			}
			l = binary.BigEndian.Uint64(ext[:])
		}
		if c.masked {
			if _, err := io.ReadFull(c.br, c.mask[:]); err != nil {
				return 0, err
			}
			c.maskIdx = 0
		}
		if opcode == 0x8 {
			return 0, io.EOF
		}
		if opcode == 0x9 || opcode == 0xA {
			if l > 0 {
				var skip [125]byte
				if _, err := io.ReadFull(c.br, skip[:min(l, 125)]); err != nil {
					return 0, err
				}
				if opcode == 0x9 {
					for i := range int(min(l, 125)) {
						if c.masked {
							skip[i] ^= c.mask[i%4]
						}
					}
					_ = c.writeFrame(0xA, skip[:min(l, 125)])
				}
			}
			continue
		}
		c.rem = l
	}
	want := min(uint64(len(p)), c.rem)
	n, err := c.br.Read(p[:want])
	if n > 0 {
		if c.masked {
			for i := range n {
				p[i] ^= c.mask[(c.maskIdx+i)%4]
			}
			c.maskIdx = (c.maskIdx + n) % 4
		}
		c.rem -= uint64(n)
	}
	return n, err
}

func (c *wsBinaryConn) Write(p []byte) (int, error) {
	if err := c.writeFrame(0x2, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *wsBinaryConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	maskBit := byte(0)
	if !c.serverMode {
		maskBit = 0x80
	}
	n := len(payload)
	hl := 2
	switch {
	case n < 126:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hl = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hl = 10
	}
	var mask [4]byte
	if !c.serverMode {
		copy(hdr[hl:hl+4], mask[:])
		hl += 4
	}
	frame := make([]byte, hl+n)
	copy(frame[:hl], hdr[:hl])
	copy(frame[hl:], payload)
	_, err := c.conn.Write(frame)
	return err
}

func (c *wsBinaryConn) Close() error                       { return c.conn.Close() }
func (c *wsBinaryConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *wsBinaryConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *wsBinaryConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *wsBinaryConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *wsBinaryConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
