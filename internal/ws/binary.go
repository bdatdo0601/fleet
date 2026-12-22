package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// BinaryConn adapts an upgraded RFC 6455 WebSocket connection into a net.Conn carrying binary frames.
type BinaryConn struct {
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

// NewBinaryConn wraps an already-upgraded WebSocket net.Conn as a BinaryConn.
func NewBinaryConn(conn net.Conn, br *bufio.Reader, serverMode bool) *BinaryConn {
	if br == nil {
		br = bufio.NewReader(conn)
	}
	return &BinaryConn{conn: conn, br: br, serverMode: serverMode}
}

// UpgradeBinary performs an RFC 6455 server-side WebSocket handshake and returns a BinaryConn.
// When subprotocol is non-empty and offered in Sec-WebSocket-Protocol, it is echoed back.
func UpgradeBinary(w http.ResponseWriter, r *http.Request, subprotocol string) (*BinaryConn, error) {
	if r.Method != http.MethodGet {
		return nil, errors.New("websocket upgrade requires GET")
	}
	if !headerContainsToken(r.Header.Values("Connection"), "upgrade") ||
		!headerContainsToken(r.Header.Values("Upgrade"), "websocket") {
		return nil, errors.New("missing websocket upgrade headers")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		return nil, errors.New("unsupported Sec-WebSocket-Version")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("response writer does not support hijacking")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	var resp strings.Builder
	resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	resp.WriteString("Upgrade: websocket\r\n")
	resp.WriteString("Connection: Upgrade\r\n")
	resp.WriteString("Sec-WebSocket-Accept: " + AcceptHash(key) + "\r\n")
	if sp := strings.TrimSpace(subprotocol); sp != "" && headerContainsToken(r.Header.Values("Sec-WebSocket-Protocol"), sp) {
		resp.WriteString("Sec-WebSocket-Protocol: " + sp + "\r\n")
	}
	resp.WriteString("\r\n")
	_ = conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	if _, err := io.WriteString(conn, resp.String()); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return NewBinaryConn(conn, rw.Reader, true), nil
}

// DialBinaryWithHeaders connects to a ws:// or wss:// endpoint and wraps it as a BinaryConn.
func DialBinaryWithHeaders(ctx context.Context, rawURL string, tlsCfg *tls.Config, headers map[string]string, timeout time.Duration) (*BinaryConn, error) {
	u, host, hostname, err := wsDialTarget(rawURL)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = handshakeTimeout
	}
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	if u.Scheme == "wss" {
		cfg := &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12}
		if tlsCfg != nil {
			cfg = tlsCfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = hostname
			}
		}
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: cfg}).DialContext(ctx, "tcp", host)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, err
	}
	br, err := performHandshake(ctx, conn, u, headers)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return NewBinaryConn(conn, br, false), nil
}

func (c *BinaryConn) Read(p []byte) (int, error) {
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
		if l > wsMaxFrameBytes {
			return 0, errors.New("websocket frame exceeds maximum size")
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
			if err := c.handleControlFrame(opcode, l); err != nil {
				return 0, err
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

func (c *BinaryConn) handleControlFrame(opcode byte, l uint64) error {
	if l > 125 {
		return errors.New("websocket control frame exceeds 125 bytes")
	}
	if l == 0 {
		if opcode == 0x9 {
			_ = c.writeFrame(0xA, nil)
		}
		return nil
	}
	var payload [125]byte
	if _, err := io.ReadFull(c.br, payload[:l]); err != nil {
		return err
	}
	if c.masked {
		for i := range int(l) {
			payload[i] ^= c.mask[i%4]
		}
	}
	if opcode == 0x9 {
		_ = c.writeFrame(0xA, payload[:l])
	}
	return nil
}

func (c *BinaryConn) Write(p []byte) (int, error) {
	if err := c.writeFrame(0x2, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *BinaryConn) writeFrame(opcode byte, payload []byte) error {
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
		_, _ = rand.Read(mask[:])
		copy(hdr[hl:hl+4], mask[:])
		hl += 4
	}
	frame := make([]byte, hl+n)
	copy(frame[:hl], hdr[:hl])
	if !c.serverMode {
		for i := range n {
			frame[hl+i] = payload[i] ^ mask[i%4]
		}
	} else {
		copy(frame[hl:], payload)
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *BinaryConn) Close() error                       { return c.conn.Close() }
func (c *BinaryConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *BinaryConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *BinaryConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *BinaryConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *BinaryConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
