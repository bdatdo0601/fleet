package server

import (
	"encoding/json"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func registerNodeWSRoute(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/node/ws", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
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

		for {
			raw, err := conn.ReadText(r.Context())
			if err != nil {
				return nil
			}
			var frame agents.NodeFrame
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			switch frame.Type {
			case "hello":
				if frame.Hello == nil {
					continue
				}
				hello := *frame.Hello
				hello.Device = device
				if fleet.Broker != nil {
					fleet.Broker.Register(device, conn, hello)
				}
				_ = fleet.Agents.UpsertNode(hello, true)
			case "snapshot":
				if frame.Snapshot == nil {
					continue
				}
				_ = fleet.Agents.ApplyNodeSnapshot(device, *frame.Snapshot)
			case "heartbeat":
				if frame.Heartbeat == nil {
					continue
				}
				_ = fleet.Agents.TouchDeviceSessions(device, frame.Heartbeat.RawIDs)
			case "event":
				if frame.Event == nil {
					continue
				}
				_, _ = fleet.Agents.ApplyNodeEvent(device, *frame.Event)
			case "rpc_resp":
				if frame.RPCResp != nil && fleet.Broker != nil {
					fleet.Broker.HandleRPCResponse(*frame.RPCResp)
				}
			}
		}
	}))
}
