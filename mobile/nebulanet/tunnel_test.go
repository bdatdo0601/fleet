package nebulanet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackhq/nebula/cert"
	"golang.org/x/net/dns/dnsmessage"
)

type testEvent struct {
	eventType string
	data      string
}

type recordingSSEHandler struct {
	mu     sync.Mutex
	events []testEvent
	errs   []string
	closed chan struct{}
	notify chan struct{}
}

func newRecordingSSEHandler() *recordingSSEHandler {
	return &recordingSSEHandler{
		closed: make(chan struct{}),
		notify: make(chan struct{}, 16),
	}
}

func (h *recordingSSEHandler) OnEvent(eventType, data string) {
	h.mu.Lock()
	h.events = append(h.events, testEvent{eventType: eventType, data: data})
	h.mu.Unlock()
	select {
	case h.notify <- struct{}{}:
	default:
	}
}

func (h *recordingSSEHandler) OnError(errMsg string) {
	h.mu.Lock()
	h.errs = append(h.errs, errMsg)
	h.mu.Unlock()
}

func (h *recordingSSEHandler) OnClose() {
	close(h.closed)
}

func (h *recordingSSEHandler) snapshot() ([]testEvent, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	evCopy := append([]testEvent(nil), h.events...)
	errCopy := append([]string(nil), h.errs...)
	return evCopy, errCopy
}

func freeLoopbackUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate loopback UDP port: %v", err)
	}
	defer func() { _ = pc.Close() }()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

func issueTestCerts(t *testing.T) (caPEM, lhCertPEM, lhKeyPEM, cliCertPEM, cliKeyPEM string) {
	t.Helper()
	now := time.Now().Add(-1 * time.Minute)
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTBS := &cert.TBSCertificate{
		Version:   cert.Version1,
		Name:      "test-ca",
		IsCA:      true,
		NotBefore: now,
		NotAfter:  now.Add(24 * time.Hour),
		PublicKey: caPub,
		Curve:     cert.Curve_CURVE25519,
	}
	caCert, err := caTBS.Sign(nil, cert.Curve_CURVE25519, caPriv)
	if err != nil {
		t.Fatalf("sign CA cert: %v", err)
	}
	caBytes, err := caCert.MarshalPEM()
	if err != nil {
		t.Fatal(err)
	}

	signNode := func(name, cidr string) (string, string) {
		kp, err := GenerateKeypair()
		if err != nil {
			t.Fatal(err)
		}
		pubBytes, _, _, err := cert.UnmarshalPublicKeyFromPEM([]byte(kp.PublicKeyPEM))
		if err != nil {
			t.Fatal(err)
		}
		pfx, err := netip.ParsePrefix(cidr)
		if err != nil {
			t.Fatal(err)
		}
		tbs := &cert.TBSCertificate{
			Version:   cert.Version1,
			Name:      name,
			Networks:  []netip.Prefix{pfx},
			Groups:    []string{"admin"},
			NotBefore: now,
			NotAfter:  now.Add(12 * time.Hour),
			PublicKey: pubBytes,
			Curve:     cert.Curve_CURVE25519,
		}
		nodeCert, err := tbs.Sign(caCert, cert.Curve_CURVE25519, caPriv)
		if err != nil {
			t.Fatalf("sign node cert %s: %v", name, err)
		}
		certBytes, err := nodeCert.MarshalPEM()
		if err != nil {
			t.Fatal(err)
		}
		return string(certBytes), kp.PrivateKeyPEM
	}

	lhCertPEM, lhKeyPEM = signNode("lighthouse", "10.99.0.1/24")
	cliCertPEM, cliKeyPEM = signNode("pw3-charm", "10.99.0.2/24")
	return string(caBytes), lhCertPEM, lhKeyPEM, cliCertPEM, cliKeyPEM
}

func buildNebulaYAML(caPEM, certPEM, keyPEM string, port int, isLighthouse bool, lhPort int) string {
	indentPEM := func(s string) string {
		lines := strings.Split(strings.TrimSpace(s), "\n")
		for i := range lines {
			lines[i] = "    " + lines[i]
		}
		return strings.Join(lines, "\n")
	}

	staticMap := ""
	lighthouseCfg := fmt.Sprintf(`lighthouse:
  am_lighthouse: %t
  interval: 10`, isLighthouse)
	if !isLighthouse {
		staticMap = fmt.Sprintf(`static_host_map:
  "10.99.0.1": ["127.0.0.1:%d"]
`, lhPort)
		lighthouseCfg = `lighthouse:
  am_lighthouse: false
  interval: 10
  hosts:
    - "10.99.0.1"`
	}

	return fmt.Sprintf(`pki:
  ca: |
%s
  cert: |
%s
  key: |
%s
%s%s
listen:
  host: 127.0.0.1
  port: %d
tun:
  mtu: 1300
firewall:
  outbound:
    - port: any
      proto: any
      host: any
  inbound:
    - port: any
      proto: any
      host: any
`, indentPEM(caPEM), indentPEM(certPEM), indentPEM(keyPEM), staticMap, lighthouseCfg, port)
}

func TestGenerateKeypair(t *testing.T) {
	kp, err := GenerateKeypair()
	if err != nil {
		t.Fatalf("GenerateKeypair failed: %v", err)
	}
	if !strings.Contains(kp.PublicKeyPEM, "BEGIN NEBULA X25519 PUBLIC KEY") ||
		!strings.Contains(kp.PublicKeyPEM, "END NEBULA X25519 PUBLIC KEY") {
		t.Fatalf("unexpected public key PEM: %q", kp.PublicKeyPEM)
	}
	if !strings.Contains(kp.PrivateKeyPEM, "BEGIN NEBULA X25519 PRIVATE KEY") ||
		!strings.Contains(kp.PrivateKeyPEM, "END NEBULA X25519 PRIVATE KEY") {
		t.Fatalf("unexpected private key PEM: %q", kp.PrivateKeyPEM)
	}
	if _, _, _, err := cert.UnmarshalPublicKeyFromPEM([]byte(kp.PublicKeyPEM)); err != nil {
		t.Fatalf("unmarshal public key failed: %v", err)
	}
	if _, _, _, err := cert.UnmarshalPrivateKeyFromPEM([]byte(kp.PrivateKeyPEM)); err != nil {
		t.Fatalf("unmarshal private key failed: %v", err)
	}
}

func TestParseDNSServers(t *testing.T) {
	got := parseDNSServers([]string{" 10.213.0.1", "invalid", "10.213.0.1", "10.213.0.1", "10.213.0.2"})
	// " 10.213.0.1" is invalid because netip.ParseAddr rejects whitespace; valid ones are deduped.
	if len(got) != 2 || got[0] != netip.MustParseAddr("10.213.0.1") || got[1] != netip.MustParseAddr("10.213.0.2") {
		t.Fatalf("unexpected parseDNSServers output: %+v", got)
	}
}

func startTestMeshDNS(t *testing.T, lhTun *Tunnel) {
	t.Helper()
	pc, err := lhTun.dev.Net().ListenUDPAddrPort(netip.MustParseAddrPort("10.99.0.1:53"))
	if err != nil {
		t.Fatalf("listen UDP 53 on lighthouse netstack: %v", err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = pc.Close()
		<-done
	})
	go func() {
		defer close(done)
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			hdr, err := p.Start(buf[:n])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			respHdr := dnsmessage.Header{
				ID:            hdr.ID,
				Response:      true,
				Authoritative: true,
			}
			b := dnsmessage.NewBuilder(make([]byte, 0, 128), respHdr)
			_ = b.StartQuestions()
			_ = b.Question(q)
			_ = b.StartAnswers()
			if q.Name.String() == "fleet.test." && q.Type == dnsmessage.TypeA {
				_ = b.AResource(
					dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
					dnsmessage.AResource{A: [4]byte{10, 99, 0, 1}},
				)
			}
			out, err := b.Finish()
			if err == nil {
				_, _ = pc.WriteTo(out, addr)
			}
		}
	}()
}

func TestNebulaNetstackEndToEndHTTPAndSSE(t *testing.T) {
	caPEM, lhCert, lhKey, cliCert, cliKey := issueTestCerts(t)

	var lhTun *Tunnel
	var lhPort int
	var err error
	for range 5 {
		lhPort = freeLoopbackUDPPort(t)
		lhYAML := buildNebulaYAML(caPEM, lhCert, lhKey, lhPort, true, 0)
		lhTun, err = Start(lhYAML)
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("start lighthouse tunnel: %v", err)
	}
	defer func() { _ = lhTun.Close() }()

	if lhTun.LocalIP() != "10.99.0.1" {
		t.Fatalf("expected lighthouse IP 10.99.0.1, got %q", lhTun.LocalIP())
	}

	startTestMeshDNS(t, lhTun)

	ln, err := lhTun.ListenTCPAddrPort(netip.MustParseAddrPort("10.99.0.1:8080"))
	if err != nil {
		t.Fatalf("listen on nebula netstack: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/assistant/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("POST /v1/assistant/messages", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !strings.Contains(string(body), `"modality":"voice"`) {
			http.Error(w, "missing voice modality", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"queued"}`)
	})
	mux.HandleFunc("POST /v1/assistant/files", func(w http.ResponseWriter, r *http.Request) {
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if hdr.Filename != "clip.ogg" || string(data) != "opus-bytes" {
			http.Error(w, "unexpected upload", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"file":{"id":"f_1"}}`)
	})
	mux.HandleFunc("GET /v1/assistant/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "event: delta\ndata: {\"text\":\"hi\"}\n\n")
		_, _ = io.WriteString(w, "event: done\ndata: {}\n\n")
		flusher.Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /v1/assistant/tts", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), `"text"`) {
			http.Error(w, "bad tts payload", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte{0x49, 0x44, 0x33, 0x00, 0x01})
	})

	srv := &http.Server{Handler: mux}
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(ln)
	}()
	defer func() {
		_ = srv.Close()
		<-srvDone
	}()

	var cli *Client
	for range 5 {
		cliPort := freeLoopbackUDPPort(t)
		cliYAML := buildNebulaYAML(caPEM, cliCert, cliKey, cliPort, false, lhPort)
		cli, err = NewClient(cliYAML, "http://10.99.0.1:8080", "", 5000)
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("start client: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if cli.LocalIP() != "10.99.0.2" {
		t.Fatalf("expected client IP 10.99.0.2, got %q", cli.LocalIP())
	}

	gotStatus, err := cli.Get("/v1/assistant/status")
	if err != nil || gotStatus != `{"ok":true}` {
		t.Fatalf("GET status failed: body=%q err=%v", gotStatus, err)
	}

	gotDNSStatus, err := cli.Get("http://fleet.test:8080/v1/assistant/status")
	if err != nil || gotDNSStatus != `{"ok":true}` {
		t.Fatalf("GET status via mesh DNS failed: body=%q err=%v", gotDNSStatus, err)
	}

	gotMsg, err := cli.PostJSON("/v1/assistant/messages", `{"channel":"general","content":"status","client_context":{"device":"pw3-charm","modality":"voice"}}`)
	if err != nil || gotMsg != `{"status":"queued"}` {
		t.Fatalf("POST messages failed: body=%q err=%v", gotMsg, err)
	}

	gotUpload, err := cli.UploadFile("/v1/assistant/files", "file", "clip.ogg", "audio/ogg", []byte("opus-bytes"))
	if err != nil || gotUpload != `{"file":{"id":"f_1"}}` {
		t.Fatalf("UploadFile failed: body=%q err=%v", gotUpload, err)
	}

	gotTTS, err := cli.PostJSONBytes("/v1/assistant/tts", `{"text":"hello"}`)
	if err != nil || len(gotTTS) != 5 || gotTTS[0] != 0x49 || gotTTS[4] != 0x01 {
		t.Fatalf("PostJSONBytes failed: bytes=%v err=%v", gotTTS, err)
	}

	sseRec := newRecordingSSEHandler()
	handle, err := cli.StartSSE("/v1/assistant/stream", sseRec)
	if err != nil {
		t.Fatalf("StartSSE failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		evs, errs := sseRec.snapshot()
		if len(errs) > 0 {
			t.Fatalf("unexpected SSE errors: %v", errs)
		}
		if len(evs) >= 2 {
			break
		}
		select {
		case <-sseRec.notify:
		case <-time.After(25 * time.Millisecond):
		}
	}

	evs, errs := sseRec.snapshot()
	if len(errs) > 0 {
		t.Fatalf("unexpected SSE errors: %v", errs)
	}
	if len(evs) != 2 || evs[0] != (testEvent{eventType: "delta", data: `{"text":"hi"}`}) || evs[1] != (testEvent{eventType: "done", data: `{}`}) {
		t.Fatalf("unexpected SSE events: %+v", evs)
	}

	handle.Stop()
	select {
	case <-sseRec.closed:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for SSE handler OnClose")
	}

	if err := cli.Close(); err != nil {
		t.Fatalf("Client.Close failed: %v", err)
	}
}

func newTestHTTPClient(baseURL string, httpClient *http.Client) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		reqClient: httpClient,
		sseClient: httpClient,
		ctx:       ctx,
		cancel:    cancel,
		streams:   make(map[*StreamHandle]struct{}),
	}
}

type callbackStopHandler struct {
	mu           sync.Mutex
	events       []testEvent
	stopOnEvent  bool
	stopOnClose  bool
	stopTarget   func()
	closed       chan struct{}
	firstEventCh chan struct{}
	once         sync.Once
}

func (h *callbackStopHandler) OnEvent(eventType, data string) {
	h.mu.Lock()
	h.events = append(h.events, testEvent{eventType: eventType, data: data})
	h.mu.Unlock()
	h.once.Do(func() { close(h.firstEventCh) })
	if h.stopOnEvent && h.stopTarget != nil {
		h.stopTarget()
	}
}

func (h *callbackStopHandler) OnError(string) {}

func (h *callbackStopHandler) OnClose() {
	if h.stopOnClose && h.stopTarget != nil {
		h.stopTarget()
	}
	close(h.closed)
}

func TestReadSSEStreamDiscardsPartialOnAbruptEOF(t *testing.T) {
	rec := newRecordingSSEHandler()
	raw := "event: delta\ndata: {\"ok\":1}\n\nevent: delta\ndata: {\"truncated\":true"
	err := readSSEStream(context.Background(), strings.NewReader(raw), rec)
	if err != nil {
		t.Fatalf("unexpected scanner error on EOF: %v", err)
	}
	evs, _ := rec.snapshot()
	if len(evs) != 1 || evs[0] != (testEvent{eventType: "delta", data: `{"ok":1}`}) {
		t.Fatalf("expected only complete first event, got %+v", evs)
	}

	errReader := io.MultiReader(
		strings.NewReader("event: delta\ndata: {\"ok\":2}\n\nevent: delta\ndata: {\"abrupt\":"),
		io.NopCloser(errReaderStub{err: io.ErrUnexpectedEOF}),
	)
	rec2 := newRecordingSSEHandler()
	err = readSSEStream(context.Background(), errReader, rec2)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF, got %v", err)
	}
	evs2, _ := rec2.snapshot()
	if len(evs2) != 1 || evs2[0] != (testEvent{eventType: "delta", data: `{"ok":2}`}) {
		t.Fatalf("expected only complete event before abrupt EOF, got %+v", evs2)
	}
}

type errReaderStub struct {
	err error
}

func (e errReaderStub) Read([]byte) (int, error) {
	return 0, e.err
}

func TestStreamHandleStopInsideCallbackDoesNotDeadlock(t *testing.T) {
	sendReady := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-sendReady:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: delta\ndata: {\"n\":1}\n\n")
		_, _ = io.WriteString(w, "event: delta\ndata: {\"n\":2}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	cli := newTestHTTPClient(srv.URL, srv.Client())
	defer func() { _ = cli.Close() }()

	var handleMu sync.Mutex
	var handle *StreamHandle
	h := &callbackStopHandler{
		stopOnEvent:  true,
		stopOnClose:  true,
		closed:       make(chan struct{}),
		firstEventCh: make(chan struct{}),
		stopTarget: func() {
			handleMu.Lock()
			s := handle
			handleMu.Unlock()
			if s != nil {
				s.Stop()
			}
		},
	}

	started, err := cli.StartSSE("/stream", h)
	if err != nil {
		t.Fatalf("StartSSE failed: %v", err)
	}
	handleMu.Lock()
	handle = started
	handleMu.Unlock()
	close(sendReady)

	select {
	case <-h.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock or timeout waiting for StreamHandle.Stop() inside callback")
	}

	h.mu.Lock()
	evs := append([]testEvent(nil), h.events...)
	h.mu.Unlock()
	if len(evs) != 1 || evs[0].data != `{"n":1}` {
		t.Fatalf("expected only first event before self-Stop, got %+v", evs)
	}
}

func TestClientResponseSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte("ok"))
			return
		}
		buf := make([]byte, 64*1024)
		for written := 0; written < maxHTTPResponseBytes+1024; written += len(buf) {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	cli := newTestHTTPClient(srv.URL, srv.Client())
	defer func() { _ = cli.Close() }()

	if got, err := cli.Get("/ok"); err != nil || got != "ok" {
		t.Fatalf("unexpected small response: got=%q err=%v", got, err)
	}
	if _, err := cli.Get("/oversized"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected response size limit error, got %v", err)
	}
}

func TestClientCloseCancelsInFlightHTTPRequest(t *testing.T) {
	reqStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(reqStarted)
		<-r.Context().Done()
	}))
	defer srv.Close()

	cli := newTestHTTPClient(srv.URL, srv.Client())

	type getResult struct {
		body string
		err  error
	}
	resCh := make(chan getResult, 1)
	go func() {
		body, err := cli.Get("/hang")
		resCh <- getResult{body: body, err: err}
	}()

	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server to receive request")
	}

	if err := cli.Close(); err != nil {
		t.Fatalf("Client.Close failed: %v", err)
	}

	select {
	case res := <-resCh:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("expected context.Canceled error after Close, got body=%q err=%v", res.body, res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight HTTP request did not abort after Client.Close")
	}

	if _, err := cli.Get("/after-close"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("expected closed error after Close, got %v", err)
	}
}
