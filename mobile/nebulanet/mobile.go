package nebulanet

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slackhq/nebula/cert"
	"golang.org/x/crypto/curve25519"
)

// Keypair holds a Nebula X25519 keypair in PEM format compatible with `fleet approve-mobile`.
type Keypair struct {
	PublicKeyPEM  string
	PrivateKeyPEM string
}

// GenerateKeypair generates a fresh Nebula X25519 keypair.
func GenerateKeypair() (*Keypair, error) {
	priv := make([]byte, curve25519.ScalarSize)
	if _, err := rand.Read(priv); err != nil {
		return nil, fmt.Errorf("read random key: %w", err)
	}
	pub, err := curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		return nil, fmt.Errorf("derive X25519 public key: %w", err)
	}
	return &Keypair{
		PublicKeyPEM:  string(cert.MarshalPublicKeyToPEM(cert.Curve_CURVE25519, pub)),
		PrivateKeyPEM: string(cert.MarshalPrivateKeyToPEM(cert.Curve_CURVE25519, priv)),
	}, nil
}

// SSEHandler receives Server-Sent Events from StartSSE.
type SSEHandler interface {
	OnEvent(eventType, data string)
	OnError(errMsg string)
	OnClose()
}

const maxHTTPResponseBytes = 16 << 20

// StreamHandle controls an active SSE subscription.
type StreamHandle struct {
	cancel        context.CancelFunc
	done          chan struct{}
	cbGoroutineID atomic.Uint64
}

// Stop cancels the SSE stream and waits for its reader goroutine to exit,
// unless invoked synchronously from inside an SSEHandler callback on that goroutine.
func (s *StreamHandle) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	gid := currentGoroutineID()
	if gid != 0 && gid == s.cbGoroutineID.Load() {
		return
	}
	<-s.done
}

// Client provides gomobile-friendly HTTP and SSE access over a userspace Nebula tunnel.
type Client struct {
	tunnel    *Tunnel
	baseURL   string
	reqClient *http.Client
	sseClient *http.Client
	ctx       context.Context
	cancel    context.CancelFunc

	mu      sync.Mutex
	closed  bool
	streams map[*StreamHandle]struct{}
}

// NewClient starts an embedded Nebula tunnel and returns a Client pointed at baseURL.
func NewClient(configYAML, baseURL, tlsCAPEM string, timeoutMs int) (*Client, error) {
	cleanURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if cleanURL == "" {
		return nil, errors.New("baseURL is required")
	}
	timeout := 30 * time.Second
	if timeoutMs > 0 {
		timeout = time.Duration(timeoutMs) * time.Millisecond
	}

	tun, err := Start(configYAML)
	if err != nil {
		return nil, err
	}
	reqClient, err := tun.HTTPClient(tlsCAPEM, timeout)
	if err != nil {
		_ = tun.Close()
		return nil, err
	}
	sseClient, err := tun.HTTPClient(tlsCAPEM, 0)
	if err != nil {
		_ = tun.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		tunnel:    tun,
		baseURL:   cleanURL,
		reqClient: reqClient,
		sseClient: sseClient,
		ctx:       ctx,
		cancel:    cancel,
		streams:   make(map[*StreamHandle]struct{}),
	}, nil
}

// LocalIP returns the Nebula overlay IP assigned to this client.
func (c *Client) LocalIP() string {
	if c == nil || c.tunnel == nil {
		return ""
	}
	return c.tunnel.LocalIP()
}

// Close cancels all active SSE streams and shuts down the Nebula tunnel.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	handles := make([]*StreamHandle, 0, len(c.streams))
	for h := range c.streams {
		handles = append(handles, h)
	}
	c.mu.Unlock()

	c.cancel()
	for _, h := range handles {
		h.Stop()
	}
	c.reqClient.CloseIdleConnections()
	c.sseClient.CloseIdleConnections()
	return c.tunnel.Close()
}

// Get sends an HTTP GET request to path relative to baseURL and returns the response body.
func (c *Client) Get(path string) (string, error) {
	return c.doRequest(http.MethodGet, path, "", nil)
}

// PostJSON sends an HTTP POST request with an application/json body to path relative to baseURL.
func (c *Client) PostJSON(path, bodyJSON string) (string, error) {
	return c.doRequest(http.MethodPost, path, "application/json", strings.NewReader(bodyJSON))
}

// PostJSONBytes sends an HTTP POST request with an application/json body and returns raw response bytes.
func (c *Client) PostJSONBytes(path, bodyJSON string) ([]byte, error) {
	return c.doRequestBytes(http.MethodPost, path, "application/json", strings.NewReader(bodyJSON))
}

// UploadFile uploads a binary payload as multipart/form-data to path relative to baseURL.
func (c *Client) UploadFile(path, fieldName, fileName, mimeType string, data []byte) (string, error) {
	if strings.TrimSpace(fieldName) == "" {
		fieldName = "file"
	}
	if strings.TrimSpace(fileName) == "" {
		fileName = "voice.ogg"
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(fieldName), escapeQuotes(fileName)))
	h.Set("Content-Type", mimeType)
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	return c.doRequest(http.MethodPost, path, mw.FormDataContentType(), &body)
}

// StartSSE subscribes to an SSE endpoint at path and dispatches parsed events to handler.
func (c *Client) StartSSE(path string, handler SSEHandler) (*StreamHandle, error) {
	if handler == nil {
		return nil, errors.New("handler is required")
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("client is closed")
	}
	ctx, cancel := context.WithCancel(c.ctx)
	handle := &StreamHandle{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	c.streams[handle] = struct{}{}
	c.mu.Unlock()

	targetURL := c.resolveURL(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		c.removeStream(handle)
		cancel()
		close(handle.done)
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.sseClient.Do(req) //nolint:bodyclose // closed in the SSE reader goroutine
	if err != nil {
		c.removeStream(handle)
		cancel()
		close(handle.done)
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		c.removeStream(handle)
		cancel()
		close(handle.done)
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	go func() {
		handle.cbGoroutineID.Store(currentGoroutineID())
		defer close(handle.done)
		defer c.removeStream(handle)
		defer func() { _ = resp.Body.Close() }()
		defer handler.OnClose()

		if err := readSSEStream(ctx, resp.Body, handler); err != nil && ctx.Err() == nil {
			handler.OnError(err.Error())
		}
	}()

	return handle, nil
}

func (c *Client) removeStream(h *StreamHandle) {
	c.mu.Lock()
	delete(c.streams, h)
	c.mu.Unlock()
}

func (c *Client) resolveURL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return c.baseURL + path
}

func (c *Client) doRequest(method, path, contentType string, body io.Reader) (string, error) {
	raw, err := c.doRequestBytes(method, path, contentType, body)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (c *Client) doRequestBytes(method, path, contentType string, body io.Reader) ([]byte, error) {
	c.mu.Lock()
	closed := c.closed
	ctx := c.ctx
	c.mu.Unlock()
	if closed {
		return nil, errors.New("client is closed")
	}

	req, err := http.NewRequestWithContext(ctx, method, c.resolveURL(path), body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.reqClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxHTTPResponseBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxHTTPResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func readSSEStream(ctx context.Context, r io.Reader, handler SSEHandler) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var eventType string
	var dataLines []string

	flush := func() {
		if len(dataLines) == 0 && eventType == "" {
			return
		}
		if eventType == "" {
			eventType = "message"
		}
		handler.OnEvent(eventType, strings.Join(dataLines, "\n"))
		eventType = ""
		dataLines = dataLines[:0]
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			flush()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon {
			val = strings.TrimPrefix(val, " ")
		}
		switch field {
		case "event":
			eventType = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}
	// Per the SSE spec, incomplete events without a blank-line terminator before EOF are discarded.
	return scanner.Err()
}

func currentGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	line, _, _ := strings.Cut(string(buf[:n]), "\n")
	rest, ok := strings.CutPrefix(line, "goroutine ")
	if !ok {
		return 0
	}
	idStr, _, _ := strings.Cut(rest, " ")
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func escapeQuotes(s string) string {
	return quoteEscaper.Replace(s)
}
