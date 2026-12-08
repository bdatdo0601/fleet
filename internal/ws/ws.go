// Package ws provides a minimal RFC 6455 WebSocket client built on Go stdlib networking.
package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsMagicGUID      = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxFrameBytes  = 4 * 1024 * 1024
	handshakeTimeout = 15 * time.Second
)

// WSConn is a minimal RFC 6455 WebSocket connection built on Go stdlib networking.
type WSConn struct {
	conn       net.Conn
	br         *bufio.Reader
	serverMode bool
	writeMu    sync.Mutex
	closeMu    sync.Mutex
	closed     bool
}

func headerContainsToken(values []string, token string) bool {
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// Upgrade performs an RFC 6455 server-side WebSocket handshake via http.Hijacker.
func Upgrade(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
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
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + AcceptHash(key) + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	if _, err := io.WriteString(conn, resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return &WSConn{conn: conn, br: rw.Reader, serverMode: true}, nil
}

func wsDialTarget(rawURL string) (u *url.URL, host, hostname string, err error) {
	u, err = url.Parse(rawURL)
	if err != nil {
		return nil, "", "", err
	}
	hostname = u.Hostname()
	if hostname == "" {
		return nil, "", "", fmt.Errorf("missing host in websocket URL %q", rawURL)
	}
	port := u.Port()
	switch u.Scheme {
	case "ws":
		if port == "" {
			port = "80"
		}
	case "wss":
		if port == "" {
			port = "443"
		}
	default:
		return nil, "", "", fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}
	return u, net.JoinHostPort(hostname, port), hostname, nil
}

func performHandshake(ctx context.Context, conn net.Conn, u *url.URL, headers map[string]string) (*bufio.Reader, error) {
	var keyRaw [16]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		return nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	var hdrBuf strings.Builder
	for k, v := range headers {
		ck := strings.TrimSpace(k)
		if ck == "" || strings.ContainsAny(ck, "\r\n:") || strings.ContainsAny(v, "\r\n") {
			continue
		}
		fmt.Fprintf(&hdrBuf, "%s: %s\r\n", ck, v)
	}
	reqStr := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n%s\r\n",
		path, u.Host, wsKey, hdrBuf.String(),
	)
	hsDeadline := time.Now().Add(handshakeTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(hsDeadline) {
		hsDeadline = dl
	}
	_ = conn.SetDeadline(hsDeadline)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if _, err := io.WriteString(conn, reqStr); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	_ = resp.Body.Close()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("websocket handshake failed: HTTP %d", resp.StatusCode)
	}
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != AcceptHash(wsKey) {
		return nil, errors.New("websocket handshake failed: invalid Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})
	return br, nil
}

// DialWS connects to a ws:// or wss:// endpoint using ctx for dial timeout/cancellation.
func DialWS(ctx context.Context, rawURL string, tlsCfg *tls.Config) (*WSConn, error) {
	return DialWSWithHeaders(ctx, rawURL, tlsCfg, nil)
}

// DialWSWithHeaders connects to a ws:// or wss:// endpoint with optional HTTP upgrade headers.
func DialWSWithHeaders(ctx context.Context, rawURL string, tlsCfg *tls.Config, headers map[string]string) (*WSConn, error) {
	u, host, hostname, err := wsDialTarget(rawURL)
	if err != nil {
		return nil, err
	}

	dialer := &net.Dialer{Timeout: handshakeTimeout}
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
	return &WSConn{conn: conn, br: br}, nil
}

// DialUnixWS connects to a local RFC 6455 WebSocket server over a Unix domain socket.
func DialUnixWS(ctx context.Context, socketPath string) (*WSConn, error) {
	dialer := &net.Dialer{Timeout: handshakeTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "ws", Host: "localhost", Path: "/"}
	br, err := performHandshake(ctx, conn, u, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &WSConn{conn: conn, br: br}, nil
}

// AcceptHash computes the RFC 6455 Sec-WebSocket-Accept value for a client key.
func AcceptHash(key string) string {
	h := sha1.Sum([]byte(key + wsMagicGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// WriteText sends a text frame (masked in client mode, unmasked in server mode).
func (c *WSConn) WriteText(data []byte) error {
	return c.writeFrame(0x1, data)
}

// WritePing sends a ping control frame.
func (c *WSConn) WritePing(data []byte) error {
	return c.writeFrame(0x9, data)
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	if (opcode&0x08) != 0 && len(payload) > 125 {
		return fmt.Errorf("control frame too large: %d", len(payload))
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	maskBit := byte(0x80)
	if c.serverMode {
		maskBit = 0
	}
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	var mask [4]byte
	if !c.serverMode {
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		copy(hdr[hdrLen:hdrLen+4], mask[:])
		hdrLen += 4
	}
	frame := make([]byte, hdrLen+n)
	copy(frame[:hdrLen], hdr[:hdrLen])
	if n > 0 {
		dst := frame[hdrLen:]
		copy(dst, payload)
		if !c.serverMode {
			for i := range dst {
				dst[i] ^= mask[i%4]
			}
		}
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := c.conn.Write(frame)
	return err
}

// ReadText reads the next complete text message, answering pings transparently.
func (c *WSConn) ReadText(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetReadDeadline(dl)
	} else {
		_ = c.conn.SetReadDeadline(time.Time{})
	}
	stop := context.AfterFunc(ctx, func() {
		_ = c.conn.SetReadDeadline(time.Now())
	})
	defer func() {
		stop()
		_ = c.conn.SetReadDeadline(time.Time{})
	}()

	var msgBuf []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		switch opcode {
		case 0x8: // close
			_ = c.writeFrame(0x8, payload)
			return nil, io.EOF
		case 0x9: // ping
			_ = c.writeFrame(0xA, payload)
			continue
		case 0xA: // pong
			continue
		case 0x1, 0x2, 0x0:
			msgBuf = append(msgBuf, payload...)
			if len(msgBuf) > wsMaxFrameBytes {
				return nil, errors.New("websocket message too large")
			}
			if fin {
				return msgBuf, nil
			}
		}
	}
}

func (c *WSConn) readFrame() (bool, byte, []byte, error) {
	var b2 [2]byte
	if _, err := io.ReadFull(c.br, b2[:]); err != nil {
		return false, 0, nil, err
	}
	fin := (b2[0] & 0x80) != 0
	opcode := b2[0] & 0x0f
	masked := (b2[1] & 0x80) != 0
	length := uint64(b2[1] & 0x7f)

	if c.serverMode && !masked {
		return false, 0, nil, errors.New("unmasked client frame")
	}
	if (opcode & 0x08) != 0 {
		if !fin {
			return false, 0, nil, errors.New("fragmented control frame")
		}
		if length > 125 {
			return false, 0, nil, fmt.Errorf("control frame too large: %d", length)
		}
	}

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > wsMaxFrameBytes {
		return false, 0, nil, fmt.Errorf("websocket frame too large: %d", length)
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, mask[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
	}
	return fin, opcode, payload, nil
}

// Close closes the underlying WebSocket TCP/TLS connection.
func (c *WSConn) Close() error {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.conn.Close()
}
