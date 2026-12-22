package ws

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBinaryConnRoundTripAndSubprotocol(t *testing.T) {
	gotProto := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.Header.Get("Sec-WebSocket-Protocol")
		bc, err := UpgradeBinary(w, r, "binary")
		if err != nil {
			t.Errorf("UpgradeBinary: %v", err)
			return
		}
		defer func() { _ = bc.Close() }()
		if err := bc.writeFrame(0x9, []byte("hb")); err != nil {
			t.Errorf("ping write: %v", err)
			return
		}
		_, _ = io.Copy(bc, bc)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	bc, err := DialBinaryWithHeaders(t.Context(), wsURL, nil, map[string]string{
		"Sec-WebSocket-Protocol": "binary",
	}, 5*time.Second)
	if err != nil {
		t.Fatalf("DialBinaryWithHeaders: %v", err)
	}
	defer func() { _ = bc.Close() }()

	if gotProto != "binary" {
		t.Fatalf("server got subprotocol %q, want %q", gotProto, "binary")
	}

	payloads := [][]byte{
		[]byte("RFB 003.008\n"),
		bytes.Repeat([]byte{0x42}, 500),
		bytes.Repeat([]byte{0xAB}, 70000),
	}
	for _, want := range payloads {
		if _, err := bc.Write(want); err != nil {
			t.Fatalf("Write len=%d: %v", len(want), err)
		}
		got := make([]byte, len(want))
		if _, err := io.ReadFull(bc, got); err != nil {
			t.Fatalf("ReadFull len=%d: %v", len(want), err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("echo mismatch for len=%d", len(want))
		}
	}
}
