package node

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
)

func TestBrowserFilterProxySecurityControls(t *testing.T) {
	t.Parallel()

	// 1. Fail closed on DNS lookup error.
	pErr := newBrowserFilterProxy("mesh.example.com", func(_ context.Context, _ string) ([]netip.Addr, error) {
		return nil, errors.New("dns boom")
	})
	if _, err := pErr.resolveAllowedAddrs(t.Context(), "example.com", 443); err == nil {
		t.Fatal("expected DNS error to fail closed")
	}

	// 2. Fail closed on empty DNS answer.
	pEmpty := newBrowserFilterProxy("mesh.example.com", func(_ context.Context, _ string) ([]netip.Addr, error) {
		return nil, nil
	})
	if _, err := pEmpty.resolveAllowedAddrs(t.Context(), "example.com", 443); err == nil {
		t.Fatal("expected empty DNS result to fail closed")
	}

	// 3. Block link-local metadata and Fleet loopback plugin ports.
	p := newBrowserFilterProxy("mesh.example.com", nil)
	for _, tc := range []struct {
		host string
		port int
	}{
		{"169.254.169.254", 80},
		{"fe80::1", 80},
		{"10.213.0.1", 443},
		{"127.0.0.1", 18421},
		{"127.0.0.1", 18428},
		{"127.0.0.1", 18429},
		{"127.0.0.1", 18431},
		{"localhost", 18421},
		{"api.mesh.example.com", 443},
	} {
		if _, err := p.resolveAllowedAddrs(t.Context(), tc.host, tc.port); err == nil {
			t.Fatalf("expected %s:%d to be blocked", tc.host, tc.port)
		}
	}

	// 4. Single DNS resolution: rebind on second call cannot bypass dialFilteredContext.
	var calls atomic.Int32
	pRebind := newBrowserFilterProxy("mesh.example.com", func(_ context.Context, _ string) ([]netip.Addr, error) {
		if calls.Add(1) == 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("10.213.0.1")}, nil
	})
	req := httptest.NewRequest(http.MethodConnect, "http://rebind.example.test:18429", nil)
	req.Host = "rebind.example.test:18429"
	rec := httptest.NewRecorder()
	pRebind.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for blocked loopback plugin port via DNS, got %d", rec.Code)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected single DNS resolution in CONNECT path, got %d", calls.Load())
	}
}
