package node

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestValidateLoopbackVNCAddr(t *testing.T) {
	for _, okAddr := range []string{"127.0.0.1:5900", "[::1]:5900", "localhost:5900"} {
		if err := ValidateLoopbackVNCAddr(okAddr); err != nil {
			t.Fatalf("expected loopback addr %q valid: %v", okAddr, err)
		}
	}
	for _, badAddr := range []string{"", "0.0.0.0:5900", "10.213.0.6:5900", "example.com:5900", "127.0.0.1"} {
		if err := ValidateLoopbackVNCAddr(badAddr); err == nil {
			t.Fatalf("expected non-loopback/invalid addr %q rejected", badAddr)
		}
	}
}

func TestVNCAgentTicketIsolationAndBridge(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Mock loopback VNC server.
	vncLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = vncLn.Close() }()
	go func() {
		for {
			c, aErr := vncLn.Accept()
			if aErr != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, "RFB 003.008\n")
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	gotBanner := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/node/rex-tunnel", func(w http.ResponseWriter, r *http.Request) {
		bc, uErr := ws.UpgradeBinary(w, r, "")
		if uErr != nil {
			t.Errorf("UpgradeBinary: %v", uErr)
			return
		}
		yCfg := yamux.DefaultConfig()
		yCfg.LogOutput = io.Discard
		sess, yErr := yamux.Server(bc, yCfg)
		if yErr != nil {
			_ = bc.Close()
			t.Errorf("yamux server: %v", yErr)
			return
		}
		defer func() { _ = sess.Close() }()
		st, sErr := sess.OpenStream()
		if sErr != nil {
			t.Errorf("OpenStream: %v", sErr)
			return
		}
		defer func() { _ = st.Close() }()
		buf := make([]byte, len("RFB 003.008\n"))
		if _, rErr := io.ReadFull(st, buf); rErr != nil {
			t.Errorf("ReadFull banner: %v", rErr)
			return
		}
		gotBanner <- string(buf)
		<-sess.CloseChan()
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	agent, err := NewVNCAgent(VNCAgentOpts{
		Device:    "mbpppf2",
		APIURL:    ts.URL,
		VNCAddr:   vncLn.Addr().String(),
		HubPubKey: pub,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.CloseAll()

	now := time.Now().UTC()
	rexTicket, err := auth.SignRexTicket(priv, auth.RexLeaseTicket{
		LeaseID:      "rex-1",
		Service:      "rex",
		TargetDevice: "mbpppf2",
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.HandleLeaseOpen(t.Context(), vncControlFrame{LeaseID: "rex-1", Ticket: rexTicket}); err == nil || !strings.Contains(err.Error(), "service") {
		t.Fatalf("expected rex ticket rejected by vnc-agent, got %v", err)
	}

	vncTicket, err := auth.SignRexTicket(priv, auth.RexLeaseTicket{
		LeaseID:      "vnc-1",
		Service:      "vnc",
		TargetDevice: "mbpppf2",
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.HandleLeaseOpen(t.Context(), vncControlFrame{LeaseID: "vnc-1", Ticket: vncTicket}); err != nil {
		t.Fatalf("HandleLeaseOpen vnc-1: %v", err)
	}
	select {
	case b := <-gotBanner:
		if b != "RFB 003.008\n" {
			t.Fatalf("unexpected banner %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RFB banner")
	}

	agent.HandleLeaseClose("vnc-1")
	agent.mu.Lock()
	remaining := len(agent.tunnels)
	agent.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 active tunnels after close, got %d", remaining)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestVNCAgentKeepaliveAndDialErrorLogging(t *testing.T) {
	var connCount atomic.Int32
	connected := make(chan struct{}, 4)

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	streamClosed := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/node/vnc-agent", func(w http.ResponseWriter, r *http.Request) {
		conn, uErr := ws.Upgrade(w, r)
		if uErr != nil {
			t.Errorf("ws.Upgrade: %v", uErr)
			return
		}
		defer func() { _ = conn.Close() }()
		connCount.Add(1)
		select {
		case connected <- struct{}{}:
		default:
		}
		for {
			if _, rErr := conn.ReadText(r.Context()); rErr != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /v1/node/rex-tunnel", func(w http.ResponseWriter, r *http.Request) {
		bc, uErr := ws.UpgradeBinary(w, r, "")
		if uErr != nil {
			t.Errorf("UpgradeBinary: %v", uErr)
			return
		}
		yCfg := yamux.DefaultConfig()
		yCfg.LogOutput = io.Discard
		sess, yErr := yamux.Server(bc, yCfg)
		if yErr != nil {
			_ = bc.Close()
			t.Errorf("yamux server: %v", yErr)
			return
		}
		defer func() { _ = sess.Close() }()
		st, sErr := sess.OpenStream()
		if sErr != nil {
			t.Errorf("OpenStream: %v", sErr)
			return
		}
		defer func() { _ = st.Close() }()
		// Wait until remote side closes the stream after dial failure.
		_, _ = io.Copy(io.Discard, st)
		select {
		case streamClosed <- struct{}{}:
		default:
		}
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Part 1: Keepalive prevents disconnect past WSPongTimeout.
	var stderr syncBuffer
	agent, err := NewVNCAgent(VNCAgentOpts{
		Device:         "mbp",
		APIURL:         ts.URL,
		VNCAddr:        "127.0.0.1:5900",
		HubPubKey:      pub,
		WSPingInterval: 25 * time.Millisecond,
		WSPongTimeout:  90 * time.Millisecond,
		Stderr:         &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan error, 1)
	go func() {
		runDone <- agent.Run(ctx)
	}()

	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for vnc-agent connection")
	}

	time.Sleep(220 * time.Millisecond)
	if got := connCount.Load(); got != 1 {
		cancel()
		<-runDone
		t.Fatalf("expected vnc-agent to stay on 1 connection past pong timeout, got %d (stderr: %s)", got, stderr.String())
	}
	cancel()
	select {
	case rErr := <-runDone:
		if rErr != nil {
			t.Fatalf("Run returned unexpected error: %v", rErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Run to exit after cancel")
	}

	// Part 2: Closed loopback port logs dial failure to Stderr.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	var dialStderr syncBuffer
	dialAgent, err := NewVNCAgent(VNCAgentOpts{
		Device:      "mbp",
		APIURL:      ts.URL,
		VNCAddr:     closedAddr,
		HubPubKey:   pub,
		DialTimeout: 2 * time.Second,
		Stderr:      &dialStderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dialAgent.CloseAll()

	now := time.Now().UTC()
	vncTicket, err := auth.SignRexTicket(priv, auth.RexLeaseTicket{
		LeaseID:      "vnc-dial-fail",
		Service:      "vnc",
		TargetDevice: "mbp",
		IssuedAt:     now.Unix(),
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dialAgent.HandleLeaseOpen(t.Context(), vncControlFrame{LeaseID: "vnc-dial-fail", Ticket: vncTicket}); err != nil {
		t.Fatalf("HandleLeaseOpen: %v", err)
	}
	select {
	case <-streamClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream close after dial failure")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		out := dialStderr.String()
		if strings.Contains(out, "dial") && strings.Contains(out, "failed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected stderr to log dial failure, got %q", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVNCAgentRequestHeadersIncludesLocalEdgeHeaders(t *testing.T) {
	t.Setenv("FLEET_EDGE_TOKEN", "vnc-edge-tok")

	agent, err := NewVNCAgent(VNCAgentOpts{
		Device:     "mini",
		APIURL:     "http://127.0.0.1:7443",
		AdminToken: "vnc-admin-tok",
	})
	if err != nil {
		t.Fatalf("NewVNCAgent mini: %v", err)
	}
	hdrs := agent.requestHeaders()
	if hdrs["X-Fleet-Admin-Token"] != "vnc-admin-tok" ||
		hdrs["X-Fleet-Edge-Token"] != "vnc-edge-tok" ||
		hdrs["X-Fleet-Client-IP"] != "127.0.0.1" {
		t.Fatalf("unexpected vnc-agent headers: %+v", hdrs)
	}

	remote, err := NewVNCAgent(VNCAgentOpts{
		Device: "mbp",
		APIURL: "https://fleet.example.test",
	})
	if err != nil {
		t.Fatalf("NewVNCAgent mbp: %v", err)
	}
	if got := remote.requestHeaders(); got != nil {
		t.Fatalf("expected nil headers for remote https APIURL without admin token, got %+v", got)
	}
}
