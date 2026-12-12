package observability

import (
	"bufio"
	"cmp"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type countingReadCloser struct {
	inner io.ReadCloser
	bytes *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.inner.Read(p)
	if n > 0 {
		c.bytes.Add(int64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error {
	return c.inner.Close()
}

type countingResponseWriter struct {
	w      http.ResponseWriter
	status int
	bytes  int64
}

func (rw *countingResponseWriter) Header() http.Header {
	return rw.w.Header()
}

func (rw *countingResponseWriter) WriteHeader(code int) {
	if rw.status == 0 {
		rw.status = code
	}
	rw.w.WriteHeader(code)
}

func (rw *countingResponseWriter) Write(p []byte) (int, error) {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	n, err := rw.w.Write(p)
	rw.bytes += int64(n)
	return n, err
}

func (rw *countingResponseWriter) Flush() {
	if fl, ok := rw.w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (rw *countingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := rw.w.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacker not supported")
	}
	return hj.Hijack()
}

// Unwrap allows http.ResponseController to reach the underlying ResponseWriter.
func (rw *countingResponseWriter) Unwrap() http.ResponseWriter {
	return rw.w
}

func shouldSkipHTTPMetrics(path string) bool {
	return path == "/api/v1/import/prometheus" || path == "/insert/jsonline"
}

// WrapHTTPHandler instruments HTTP request latency, count, and ingress/egress byte totals.
func WrapHTTPHandler(
	defaultService string,
	classifyFn func(*http.Request) (service, subdomain string),
	hose *Hose,
	next http.Handler,
) http.Handler {
	if next == nil || hose == nil || hose.noop {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldSkipHTTPMetrics(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		var inBytes atomic.Int64
		if r.Body != nil {
			r.Body = &countingReadCloser{inner: r.Body, bytes: &inBytes}
		}
		rw := &countingResponseWriter{w: w}
		start := time.Now()
		next.ServeHTTP(rw, r)

		ingress := inBytes.Load()
		if ingress == 0 && r.ContentLength > 0 {
			ingress = r.ContentLength
		}
		status := cmp.Or(rw.status, http.StatusOK)
		service := defaultService
		subdomain := ""
		if classifyFn != nil {
			s, sub := classifyFn(r)
			service = cmp.Or(s, service)
			subdomain = sub
		}
		hose.RecordHTTPRequest(HTTPMetricEvent{
			Service:      service,
			Subdomain:    subdomain,
			Method:       r.Method,
			StatusCode:   status,
			Duration:     time.Since(start),
			IngressBytes: ingress,
			EgressBytes:  rw.bytes,
		})
	})
}

// SubdomainFromHost extracts the leading label from a host[:port] header value.
func SubdomainFromHost(rawHost string) string {
	host := strings.TrimSpace(rawHost)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	sub, rest, ok := strings.Cut(host, ".")
	if !ok || rest == "" {
		return "root"
	}
	return cmp.Or(sub, "root")
}
