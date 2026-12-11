package ws

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func readServerFrame(t *testing.T, r io.Reader) (fin bool, opcode byte, masked bool, payload []byte) {
	t.Helper()
	var b2 [2]byte
	if _, err := io.ReadFull(r, b2[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	fin = (b2[0] & 0x80) != 0
	opcode = b2[0] & 0x0f
	masked = (b2[1] & 0x80) != 0
	length := uint64(b2[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			t.Fatalf("read 16-bit len: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			t.Fatalf("read 64-bit len: %v", err)
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			t.Fatalf("read mask: %v", err)
		}
	}
	payload = make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		t.Fatalf("read payload: %v", err)
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, opcode, masked, payload
}

func writeServerFrame(t *testing.T, w io.Writer, fin bool, opcode byte, payload []byte) {
	t.Helper()
	var hdr [10]byte
	if fin {
		hdr[0] = 0x80 | (opcode & 0x0f)
	} else {
		hdr[0] = opcode & 0x0f
	}
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := w.Write(hdr[:hdrLen]); err != nil {
		t.Fatalf("write frame hdr: %v", err)
	}
	if n > 0 {
		if _, err := w.Write(payload); err != nil {
			t.Fatalf("write frame payload: %v", err)
		}
	}
}

func acceptWSUpgrade(t *testing.T, ln net.Listener) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read upgrade req: %v", err)
	}
	key := req.Header.Get("Sec-WebSocket-Key")
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + AcceptHash(key) + "\r\n\r\n"
	if _, err := io.WriteString(conn, resp); err != nil {
		_ = conn.Close()
		t.Fatalf("write 101: %v", err)
	}
	return conn, br, req.Host
}

func TestFramingMaskingPingFragmentationAndClose(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		conn, br, _ := acceptWSUpgrade(t, ln)
		defer func() { _ = conn.Close() }()

		// 1. Client small frame must be masked.
		fin, op, masked, p := readServerFrame(t, br)
		if !fin || op != 0x1 || !masked || string(p) != "hello" {
			t.Errorf("unexpected small frame: fin=%v op=%x masked=%v payload=%q", fin, op, masked, p)
		}

		// 2. Client medium (>126B) frame must be masked and use 126-length encoding.
		fin, op, masked, p = readServerFrame(t, br)
		if !fin || op != 0x1 || !masked || string(p) != strings.Repeat("a", 300) {
			t.Errorf("unexpected medium frame: fin=%v op=%x masked=%v len=%d", fin, op, masked, len(p))
		}

		// 3. Server sends ping -> client must reply pong; then fragmented text -> client reassembles.
		writeServerFrame(t, conn, true, 0x9, []byte("ping-1"))
		fin, op, masked, p = readServerFrame(t, br)
		if !fin || op != 0xA || !masked || string(p) != "ping-1" {
			t.Errorf("expected masked pong, got fin=%v op=%x masked=%v payload=%q", fin, op, masked, p)
		}

		writeServerFrame(t, conn, false, 0x1, []byte("part1-"))
		writeServerFrame(t, conn, true, 0x0, []byte("part2"))

		// 4. Server sends close frame -> client echoes close and returns io.EOF.
		writeServerFrame(t, conn, true, 0x8, nil)
		_, op, masked, _ = readServerFrame(t, br)
		if op != 0x8 || !masked {
			t.Errorf("expected masked close echo, got op=%x masked=%v", op, masked)
		}
	}()

	c, err := DialWS(t.Context(), "ws://"+ln.Addr().String()+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	if err := c.WriteText([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteText([]byte(strings.Repeat("a", 300))); err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadText(t.Context())
	if err != nil || string(got) != "part1-part2" {
		t.Fatalf("ReadText fragmented got (%q, %v)", got, err)
	}
	if _, err := c.ReadText(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF on close frame, got %v", err)
	}
	<-srvDone
}

func TestReadTextCancelMidRead(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, _, _ := acceptWSUpgrade(t, ln)
		accepted <- conn
	}()

	c, err := DialWS(t.Context(), "ws://"+ln.Addr().String()+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	srvConn := <-accepted
	defer func() { _ = srvConn.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err = c.ReadText(ctx)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("ReadText cancellation took too long: %v", elapsed)
	}
}

func TestIPv6URLHostPortAndDial(t *testing.T) {
	for _, tc := range []struct {
		url      string
		wantHost string
	}{
		{"ws://[::1]/chat", "[::1]:80"},
		{"wss://[::1]/chat", "[::1]:443"},
		{"ws://[::1]:8443/chat", "[::1]:8443"},
		{"ws://example.com/ws", "example.com:80"},
		{"wss://example.com/ws", "example.com:443"},
	} {
		_, host, _, err := wsDialTarget(tc.url)
		if err != nil || host != tc.wantHost {
			t.Fatalf("wsDialTarget(%q) = (%q, %v), want %q", tc.url, host, err, tc.wantHost)
		}
	}

	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer func() { _ = ln.Close() }()

	gotHost := make(chan string, 1)
	go func() {
		conn, _, host := acceptWSUpgrade(t, ln)
		gotHost <- host
		_ = conn.Close()
	}()

	addr := ln.Addr().String()
	c, err := DialWS(t.Context(), "ws://"+addr+"/v1/ws", nil)
	if err != nil {
		t.Fatalf("DialWS IPv6 failed: %v", err)
	}
	_ = c.Close()
	if h := <-gotHost; h != addr {
		t.Fatalf("expected Host %q, got %q", addr, h)
	}
}

func TestDialWSHandshakeTimeout(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	hold := make(chan struct{})
	defer close(hold)
	go func() {
		conn, aErr := ln.Accept()
		if aErr == nil {
			defer func() { _ = conn.Close() }()
			<-hold
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = DialWS(ctx, "ws://"+ln.Addr().String()+"/ws", nil)
	if err == nil {
		t.Fatal("expected handshake timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected deadline/timeout error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("DialWS did not honor handshake deadline promptly")
	}
}

func TestServerUpgradeBidirectionalAndPing(t *testing.T) {
	srvErr := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrade(w, r)
		if err != nil {
			srvErr <- err
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.WritePing([]byte("keepalive")); err != nil {
			srvErr <- err
			return
		}
		msg, err := conn.ReadText(r.Context())
		if err != nil {
			srvErr <- err
			return
		}
		srvErr <- conn.WriteText([]byte("echo:" + string(msg)))
	})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := DialWS(ctx, "ws://"+ln.Addr().String()+"/ws", nil)
	if err != nil {
		t.Fatalf("DialWS failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	if err := c.WriteText([]byte("hello-node")); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	got, err := c.ReadText(ctx)
	if err != nil {
		t.Fatalf("ReadText: %v", err)
	}
	if string(got) != "echo:hello-node" {
		t.Fatalf("got %q, want echo:hello-node", string(got))
	}
	if err := <-srvErr; err != nil {
		t.Fatalf("server error: %v", err)
	}
}

type writeCountingConn struct {
	net.Conn
	mu     sync.Mutex
	writes [][]byte
}

func (c *writeCountingConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.writes = append(c.writes, append([]byte(nil), p...))
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func TestRFC6455UpgradeVersionUnmaskedFragmentedAndControlSize(t *testing.T) {
	// 1. Upgrade rejects missing or non-13 Sec-WebSocket-Version.
	for _, ver := range []string{"", "8", "12"} {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		if ver != "" {
			req.Header.Set("Sec-WebSocket-Version", ver)
		}
		if _, err := Upgrade(httptest.NewRecorder(), req); err == nil || !strings.Contains(err.Error(), "Sec-WebSocket-Version") {
			t.Fatalf("Upgrade(version=%q) err = %v, want Sec-WebSocket-Version error", ver, err)
		}
	}

	// 2. Server-mode readFrame rejects unmasked client frames.
	srvRaw, cliRaw := net.Pipe()
	srvWS := &WSConn{conn: srvRaw, br: bufio.NewReader(srvRaw), serverMode: true}
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = cliRaw.Write([]byte{0x81, 0x08, 'u', 'n', 'm', 'a', 's', 'k', 'e', 'd'})
	})
	if _, err := srvWS.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "unmasked") {
		t.Fatalf("expected unmasked client frame error, got %v", err)
	}
	_ = srvRaw.Close()
	_ = cliRaw.Close()
	wg.Wait()

	// 3. Reject fragmented control frames and >125-byte control frames.
	srvRaw2, cliRaw2 := net.Pipe()
	cliWS := &WSConn{conn: cliRaw2, br: bufio.NewReader(cliRaw2), serverMode: false}
	wg.Go(func() {
		_, _ = srvRaw2.Write([]byte{0x09, 0x04, 'f', 'r', 'a', 'g'})
	})
	if _, err := cliWS.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "fragmented control") {
		t.Fatalf("expected fragmented control frame error, got %v", err)
	}
	_ = srvRaw2.Close()
	_ = cliRaw2.Close()
	wg.Wait()

	srvRaw3, cliRaw3 := net.Pipe()
	cliWS3 := &WSConn{conn: cliRaw3, br: bufio.NewReader(cliRaw3), serverMode: false}
	wg.Go(func() {
		hdr := []byte{0x89, 126, 0, 126}
		_, _ = srvRaw3.Write(append(hdr, bytes.Repeat([]byte("x"), 126)...))
	})
	if _, err := cliWS3.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "control frame too large") {
		t.Fatalf("expected oversized control frame error, got %v", err)
	}
	if err := cliWS3.WritePing(bytes.Repeat([]byte("p"), 126)); err == nil || !strings.Contains(err.Error(), "control frame too large") {
		t.Fatalf("expected WritePing >125B error, got %v", err)
	}
	_ = srvRaw3.Close()
	_ = cliRaw3.Close()
	wg.Wait()

	// 4. WriteText coalesces header + mask + payload into a single net.Conn.Write call.
	srvRaw4, cliRaw4 := net.Pipe()
	defer func() { _ = srvRaw4.Close(); _ = cliRaw4.Close() }()
	counting := &writeCountingConn{Conn: cliRaw4}
	wConn := &WSConn{conn: counting, br: bufio.NewReader(counting), serverMode: false}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _, _, _ = readServerFrame(t, srvRaw4)
	}()
	if err := wConn.WriteText([]byte("coalesced-payload")); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	<-readDone
	counting.mu.Lock()
	writeCalls := len(counting.writes)
	counting.mu.Unlock()
	if writeCalls != 1 {
		t.Fatalf("expected 1 coalesced Write call, got %d", writeCalls)
	}
}

func TestDialWSWithHeaders(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	gotHeader := make(chan string, 1)
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		br := bufio.NewReader(conn)
		req, rErr := http.ReadRequest(br)
		if rErr != nil {
			return
		}
		gotHeader <- req.Header.Get("X-Fleet-Admin-Token") + "|" + req.Header.Get("X-Bad")
		key := req.Header.Get("Sec-WebSocket-Key")
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+AcceptHash(key)+"\r\n\r\n")
	}()

	c, err := DialWSWithHeaders(t.Context(), "ws://"+ln.Addr().String()+"/v1/node/ws", nil, map[string]string{
		"X-Fleet-Admin-Token": "tok-123",
		"X-Bad":               "evil\r\nInjected: yes",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	if got := <-gotHeader; got != "tok-123|" {
		t.Fatalf("expected sanitized header tok-123|, got %q", got)
	}
}

func TestFramingValidationAndDoSProtection(t *testing.T) {
	t.Run("reject RSV bits and reserved opcodes", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			b0   byte
			want string
		}{
			{name: "rsv1", b0: 0xC1, want: "RSV"},
			{name: "rsv2", b0: 0xA1, want: "RSV"},
			{name: "rsv3", b0: 0x91, want: "RSV"},
			{name: "reserved data opcode", b0: 0x83, want: "opcode"},
			{name: "reserved control opcode", b0: 0x8B, want: "opcode"},
		} {
			srv, cli := net.Pipe()
			c := &WSConn{conn: cli, br: bufio.NewReader(cli), serverMode: false}
			go func() {
				_, _ = srv.Write([]byte{tc.b0, 0x02, 'h', 'i'})
			}()
			_, err := c.ReadText(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.want, err)
			}
			_ = srv.Close()
			_ = cli.Close()
		}
	})

	t.Run("reject invalid fragmentation sequences", func(t *testing.T) {
		// Unexpected continuation without initial non-FIN frame.
		srv1, cli1 := net.Pipe()
		c1 := &WSConn{conn: cli1, br: bufio.NewReader(cli1), serverMode: false}
		go func() {
			writeServerFrame(t, srv1, true, 0x0, []byte("orphan"))
		}()
		if _, err := c1.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "unexpected websocket continuation") {
			t.Fatalf("expected unexpected continuation error, got %v", err)
		}
		_ = srv1.Close()
		_ = cli1.Close()

		// New data frame while fragmented message is still open.
		srv2, cli2 := net.Pipe()
		c2 := &WSConn{conn: cli2, br: bufio.NewReader(cli2), serverMode: false}
		go func() {
			writeServerFrame(t, srv2, false, 0x1, []byte("part1"))
			writeServerFrame(t, srv2, true, 0x1, []byte("nested"))
		}()
		if _, err := c2.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "inside fragmented") {
			t.Fatalf("expected nested data frame error, got %v", err)
		}
		_ = srv2.Close()
		_ = cli2.Close()

		// Reject empty non-final continuation frame (CPU spin DoS).
		srv3, cli3 := net.Pipe()
		c3 := &WSConn{conn: cli3, br: bufio.NewReader(cli3), serverMode: false}
		go func() {
			writeServerFrame(t, srv3, false, 0x1, []byte("start"))
			writeServerFrame(t, srv3, false, 0x0, nil)
		}()
		if _, err := c3.ReadText(t.Context()); err == nil || !strings.Contains(err.Error(), "empty websocket continuation") {
			t.Fatalf("expected empty continuation frame error, got %v", err)
		}
		_ = srv3.Close()
		_ = cli3.Close()
	})

	t.Run("truncated 4MiB header fails cleanly without huge allocation", func(t *testing.T) {
		var hdr [10]byte
		hdr[0] = 0x81
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], wsMaxFrameBytes)
		var wire bytes.Buffer
		wire.Write(hdr[:])
		wire.WriteString("short")

		c := &WSConn{conn: &nopConn{}, br: bufio.NewReader(&wire), serverMode: false}
		if _, err := c.ReadText(t.Context()); err == nil {
			t.Fatal("expected error reading truncated 4MiB frame")
		}
	})
}

type nopConn struct{}

func (n *nopConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (n *nopConn) Write(p []byte) (int, error)      { return len(p), nil }
func (n *nopConn) Close() error                     { return nil }
func (n *nopConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (n *nopConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (n *nopConn) SetDeadline(time.Time) error      { return nil }
func (n *nopConn) SetReadDeadline(time.Time) error  { return nil }
func (n *nopConn) SetWriteDeadline(time.Time) error { return nil }

func TestReadTextAfterFuncDeadlineRaceAndPongRefresh(t *testing.T) {
	// 1. Concurrent ReadText completion and context cancellation must not leave a stale read deadline.
	srv, cli := net.Pipe()
	defer func() { _ = srv.Close(); _ = cli.Close() }()
	c := &WSConn{conn: cli, br: bufio.NewReader(cli), serverMode: false}

	for range 25 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := c.ReadText(ctx)
			done <- err
		}()
		writeServerFrame(t, srv, true, 0x1, []byte("ok"))
		cancel()
		<-done
	}
	// Verify connection remains usable after concurrent cancel+return cycles.
	readDone := make(chan string, 1)
	go func() {
		msg, err := c.ReadText(t.Context())
		if err != nil {
			readDone <- "ERR:" + err.Error()
			return
		}
		readDone <- string(msg)
	}()
	writeServerFrame(t, srv, true, 0x1, []byte("still-alive"))
	if got := <-readDone; got != "still-alive" {
		t.Fatalf("expected still-alive after AfterFunc race stress, got %q", got)
	}

	// 2. Pong frame refreshes pong timeout; missing pong expires ReadText.
	srv2, cli2 := net.Pipe()
	defer func() { _ = srv2.Close(); _ = cli2.Close() }()
	c2 := &WSConn{conn: cli2, br: bufio.NewReader(cli2), serverMode: false}
	c2.SetPongTimeout(90 * time.Millisecond)

	errCh := make(chan error, 1)
	go func() {
		_, err := c2.ReadText(t.Context())
		errCh <- err
	}()
	time.Sleep(55 * time.Millisecond)
	writeServerFrame(t, srv2, true, 0xA, []byte("pong"))
	time.Sleep(55 * time.Millisecond)
	select {
	case err := <-errCh:
		t.Fatalf("ReadText exited prematurely despite pong refresh: %v", err)
	default:
	}
	// Now stop sending pongs; deadline should fire within ~100ms.
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected pong timeout error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadText did not time out after pong stopped")
	}
}
