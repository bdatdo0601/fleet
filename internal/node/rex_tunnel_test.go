package node

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/ws"
)

type testWSBinaryConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	readMu  sync.Mutex
	rem     uint64
	mask    [4]byte
	masked  bool
	maskIdx int
}

func (c *testWSBinaryConn) Read(p []byte) (int, error) {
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

func (c *testWSBinaryConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	var hdr [10]byte
	hdr[0] = 0x82
	n := len(p)
	hl := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hl = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hl = 10
	}
	frame := make([]byte, hl+n)
	copy(frame[:hl], hdr[:hl])
	copy(frame[hl:], p)
	if _, err := c.conn.Write(frame); err != nil {
		return 0, err
	}
	return n, nil
}

func (c *testWSBinaryConn) Close() error                       { return c.conn.Close() }
func (c *testWSBinaryConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *testWSBinaryConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *testWSBinaryConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *testWSBinaryConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *testWSBinaryConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

func TestRexTunnelLoopbackAdminToken(t *testing.T) {
	const wantToken = "mini-loopback-admin-token"
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpDir, err := os.MkdirTemp("/tmp", "fleet-rex-tun-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Policy allowing rex tunnel.
	polPath := filepath.Join(tmpDir, "policy.json")
	if err := os.WriteFile(polPath, []byte(`{"allow_rex_tunnel":true,"max_ttl_minutes":60,"max_idle_minutes":15}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Local echo Unix socket simulating rex server.
	rexSock := filepath.Join(tmpDir, "rex.sock")
	ln, err := net.Listen("unix", rexSock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	var gotToken atomic.Value
	echoDone := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Fleet-Admin-Token")
		gotToken.Store(tok)
		if tok != wantToken {
			http.Error(w, `{"error":"missing or invalid admin token"}`, http.StatusUnauthorized)
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		rawConn, rw, hErr := hj.Hijack()
		if hErr != nil {
			return
		}
		_, _ = io.WriteString(rawConn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+ws.AcceptHash(key)+"\r\n\r\n")
		yCfg := yamux.DefaultConfig()
		yCfg.LogOutput = io.Discard
		sess, yErr := yamux.Server(&testWSBinaryConn{conn: rawConn, br: rw.Reader}, yCfg)
		if yErr != nil {
			_ = rawConn.Close()
			return
		}
		defer func() { _ = sess.Close() }()
		stream, sErr := sess.OpenStream()
		if sErr != nil {
			return
		}
		defer func() { _ = stream.Close() }()
		msg := "ping-over-mini-tunnel"
		if _, wErr := io.WriteString(stream, msg); wErr != nil {
			return
		}
		buf := make([]byte, len(msg))
		if _, rErr := io.ReadFull(stream, buf); rErr != nil {
			return
		}
		echoDone <- string(buf)
	}))
	defer srv.Close()

	signTicket := func(leaseID string) string {
		now := time.Now().UTC()
		tk, sErr := auth.SignRexTicket(priv, auth.RexLeaseTicket{
			LeaseID:        leaseID,
			TargetDevice:   "mini",
			CallerDevice:   "laptop",
			CallerSub:      "user-1",
			AuthMode:       "bearer_token",
			IssuedAt:       now.Unix(),
			ExpiresAt:      now.Add(10 * time.Minute).Unix(),
			IdleTimeoutSec: 300,
		})
		if sErr != nil {
			t.Fatal(sErr)
		}
		return tk
	}

	// 1. Wrong/missing admin token returns 401.
	t.Setenv("FLEET_ADMIN_TOKEN", "")
	mgrNoTok := NewRexTunnelManager(RexTunnelOpts{
		Device:        "mini",
		APIURL:        srv.URL,
		AdminToken:    "wrong-token",
		PolicyPath:    polPath,
		HubPubKey:     pub,
		RexSocketPath: rexSock,
	})
	if err := mgrNoTok.HandleLeaseOpen(t.Context(), agents.RexLeaseOpenFrame{
		LeaseID: "lease-bad",
		Ticket:  signTicket("lease-bad"),
	}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 rejection, got %v", err)
	}

	// 2. Explicit RexTunnelOpts.AdminToken succeeds and proxies yamux traffic.
	mgrExplicit := NewRexTunnelManager(RexTunnelOpts{
		Device:        "mini",
		APIURL:        srv.URL,
		AdminToken:    wantToken,
		PolicyPath:    polPath,
		HubPubKey:     pub,
		RexSocketPath: rexSock,
	})
	defer mgrExplicit.CloseAll()
	if err := mgrExplicit.HandleLeaseOpen(t.Context(), agents.RexLeaseOpenFrame{
		LeaseID: "lease-explicit",
		Ticket:  signTicket("lease-explicit"),
	}); err != nil {
		t.Fatalf("HandleLeaseOpen (explicit token): %v", err)
	}
	select {
	case got := <-echoDone:
		if got != "ping-over-mini-tunnel" {
			t.Fatalf("unexpected echo %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for echo over rex tunnel")
	}

	// 3. Fallback to client.LocalAdminToken via FLEET_ADMIN_TOKEN on loopback succeeds.
	t.Setenv("FLEET_ADMIN_TOKEN", wantToken)
	mgrEnv := NewRexTunnelManager(RexTunnelOpts{
		Device:        "mini",
		APIURL:        srv.URL,
		PolicyPath:    polPath,
		HubPubKey:     pub,
		RexSocketPath: rexSock,
	})
	defer mgrEnv.CloseAll()
	if err := mgrEnv.HandleLeaseOpen(t.Context(), agents.RexLeaseOpenFrame{
		LeaseID: "lease-env",
		Ticket:  signTicket("lease-env"),
	}); err != nil {
		t.Fatalf("HandleLeaseOpen (env LocalAdminToken): %v", err)
	}
	select {
	case got := <-echoDone:
		if got != "ping-over-mini-tunnel" {
			t.Fatalf("unexpected echo %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for echo over rex tunnel (env token)")
	}
}
