package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerEdgeStateRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerSyncPushRoutes(mux, fleet, route)
	mux.HandleFunc("GET /v1/edge/events", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		flusher, ok := w.(http.Flusher)
		if !ok {
			return &core.FleetError{Msg: "streaming unsupported", Status: http.StatusInternalServerError}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)

		sendSnap := func() error {
			snap, err := buildDNSRecordsSnapshot(fleet)
			if err != nil {
				return err
			}
			b, err := json.Marshal(snap)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "event: edge_state\ndata: %s\n\n", b); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}

		if err := sendSnap(); err != nil {
			return nil
		}
		ch, unsub := fleet.SubscribeEdgeState()
		defer unsub()

		keepalive := time.NewTicker(20 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return nil
			case _, open := <-ch:
				if !open {
					return nil
				}
				if err := sendSnap(); err != nil {
					return nil
				}
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return nil
				}
				flusher.Flush()
			}
		}
	}))
}
