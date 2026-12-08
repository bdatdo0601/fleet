package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

const (
	maxPreHelloNodeWSConns = 32
	nodeWSPreHelloTimeout  = 10 * time.Second
)

func reconcileSnapshotDuplicates(ctx context.Context, fleet *core.Fleet, device string, snap *agents.NodeSnapshot) {
	for _, s := range snap.Sessions {
		if strings.TrimSpace(s.Name) == "" || strings.EqualFold(strings.TrimSpace(s.State), "closed") {
			continue
		}
		if norm, ok := agents.NormalizeProvider(s.Harness); ok {
			if sid, _, idErr := agents.MakeSessionID(device, norm, strings.TrimSpace(s.RawID)); idErr == nil {
				if sess, gErr := fleet.Agents.GetSession(sid); gErr == nil {
					fleet.ReconcileDuplicateSpawn(ctx, sess)
				}
			}
		}
	}
}

func handleNodeFrame(ctx context.Context, fleet *core.Fleet, device string, conn *ws.WSConn, frame agents.NodeFrame) {
	switch frame.Type {
	case "hello":
		if frame.Hello == nil {
			return
		}
		hello := *frame.Hello
		hello.Device = device
		if fleet.Broker != nil {
			fleet.Broker.Register(device, conn, hello)
		}
		_ = fleet.Agents.UpsertNode(hello, true)
	case "snapshot":
		if frame.Snapshot == nil {
			return
		}
		_ = fleet.Agents.ApplyNodeSnapshot(device, *frame.Snapshot)
		reconcileSnapshotDuplicates(ctx, fleet, device, frame.Snapshot)
	case "heartbeat":
		if frame.Heartbeat == nil {
			return
		}
		_ = fleet.Agents.TouchDeviceSessions(device, frame.Heartbeat.RawIDs)
	case "event":
		if frame.Event == nil {
			return
		}
		if sess, aErr := fleet.Agents.ApplyNodeEvent(device, *frame.Event); aErr == nil {
			fleet.ReconcileDuplicateSpawn(ctx, sess)
		}
	case "rpc_resp":
		if frame.RPCResp != nil && fleet.Broker != nil {
			fleet.Broker.HandleRPCResponse(*frame.RPCResp)
		}
	}
}

func registerNodeWSRoute(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerNodeWSRouteWithLimits(mux, fleet, route, maxPreHelloNodeWSConns, nodeWSPreHelloTimeout)
}

func registerNodeWSRouteWithLimits(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
	maxPreHello int,
	preHelloTimeout time.Duration,
) {
	preHelloSem := make(chan struct{}, maxPreHello)
	mux.HandleFunc("GET /v1/node/ws", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		select {
		case preHelloSem <- struct{}{}:
		default:
			return &core.FleetError{Msg: "too many pending node handshakes", Status: http.StatusServiceUnavailable}
		}
		preHelloHeld := true
		releasePreHello := func() {
			if preHelloHeld {
				preHelloHeld = false
				<-preHelloSem
			}
		}
		defer releasePreHello()

		conn, err := ws.Upgrade(w, r)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		defer func() { _ = conn.Close() }()

		device := caller.Name
		defer func() {
			if fleet.Broker != nil && fleet.Broker.Unregister(device, conn) {
				_ = fleet.Agents.MarkNodeOffline(device)
			}
		}()

		helloCtx, cancelHello := context.WithTimeout(r.Context(), preHelloTimeout)
		defer cancelHello()
		helloDone := false

		for {
			readCtx := r.Context()
			if !helloDone {
				readCtx = helloCtx
			}
			raw, err := conn.ReadText(readCtx)
			if err != nil {
				return nil
			}
			var frame agents.NodeFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			handleNodeFrame(r.Context(), fleet, device, conn, frame)
			if !helloDone && frame.Type == "hello" && frame.Hello != nil {
				helloDone = true
				cancelHello()
				releasePreHello()
			}
		}
	}))
}
