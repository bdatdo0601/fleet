package server

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func registerSyncPushRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if fleet != nil && fleet.OnSyncNeeded == nil {
		fleet.OnSyncNeeded = func(ev core.SyncPushEvent) {
			go pushSyncNeeded(fleet, ev)
		}
	}

	mux.HandleFunc("POST /v1/sync/push", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Device         string `json:"device"`
			Scope          string `json:"scope"`
			Reason         string `json:"reason"`
			SkipLighthouse bool   `json:"skip_lighthouse"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		scope := core.NormalizeSyncScope(req.Scope)
		reason := cmp.Or(strings.TrimSpace(req.Reason), "admin_push:"+scope)
		target := strings.TrimSpace(req.Device)

		var syncEpoch uint64
		if scope == core.SyncScopeConfig || scope == core.SyncScopeFull {
			syncEpoch = fleet.BumpSyncEpoch()
		} else {
			syncEpoch = fleet.CurrentSyncEpoch()
		}
		var releaseSeq int64
		if pub, err := fleet.ReadRelease(); err == nil && pub != nil && pub.Manifest != nil {
			releaseSeq = pub.Manifest.Seq
		}

		lhName := ""
		if fleet.Registry != nil {
			if lh, err := fleet.Registry.Lighthouse(); err == nil && lh != nil {
				lhName = lh.Name
			}
		}
		if !req.SkipLighthouse && (target == "" || target == lhName) {
			_ = core.RequestSyncNowScoped(fleet.Root, reason, scope)
		}

		pushed := pushSyncFrames(fleet, core.SyncPushEvent{
			TargetDevice:    target,
			Reason:          reason,
			Scope:           scope,
			SyncEpoch:       syncEpoch,
			RevocationEpoch: fleet.CurrentRevocationEpoch(),
			ReleaseSeq:      releaseSeq,
		}, req.SkipLighthouse, lhName)

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"scope":          scope,
			"sync_epoch":     syncEpoch,
			"release_seq":    releaseSeq,
			"pushed_devices": pushed,
		})
		return nil
	}))

	mux.HandleFunc("POST /v1/release/check", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Reason string `json:"reason"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		triggered, rem, err := fleet.TriggerReleaseCheck(cmp.Or(strings.TrimSpace(req.Reason), "admin_release_check"))
		if err != nil {
			return err
		}
		cooldownSec := 0
		if rem > 0 {
			cooldownSec = int(math.Ceil(rem.Seconds()))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"triggered":        triggered,
			"cooldown_seconds": cooldownSec,
		})
		return nil
	}))
}

func pushSyncNeeded(fleet *core.Fleet, ev core.SyncPushEvent) {
	pushSyncFrames(fleet, ev, false, "")
}

func pushSyncFrames(fleet *core.Fleet, ev core.SyncPushEvent, skipLighthouse bool, lighthouseName string) []string {
	if fleet == nil || fleet.Broker == nil {
		return nil
	}
	frame := agents.NodeFrame{
		Type: "sync_nebula",
		SyncNebula: &agents.NodeSyncNebula{
			Reason:          ev.Reason,
			Scope:           core.NormalizeSyncScope(ev.Scope),
			SyncEpoch:       ev.SyncEpoch,
			RevocationEpoch: ev.RevocationEpoch,
			ReleaseSeq:      ev.ReleaseSeq,
		},
	}
	target := strings.TrimSpace(ev.TargetDevice)
	if target != "" {
		if fleet.Broker.SendFrame(target, frame) == nil {
			return []string{target}
		}
		return nil
	}
	var pushed []string
	for dev := range fleet.Broker.OnlineDevices() {
		if skipLighthouse && lighthouseName != "" && dev == lighthouseName {
			continue
		}
		if fleet.Broker.SendFrame(dev, frame) == nil {
			pushed = append(pushed, dev)
		}
	}
	slices.Sort(pushed)
	return pushed
}

func (s *AssistantRPCServer) registerEventDepsRoutes(mux *http.ServeMux, auth func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc) {
	registerRPC(mux, s, auth, "/rpc/v1/deps/ListEvents", "", nil, func(_ context.Context, f events.Filter) ([]events.Event, error) {
		return s.deps.ListEvents(f)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/ObservedEventCategories", "", nil, func(_ context.Context, req struct {
		Limit int `json:"limit"`
	},
	) ([]events.ObservedEventCategory, error) {
		return s.deps.ObservedEventCategories(req.Limit)
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/OwnerPolicy", "", nil, func(_ context.Context, _ struct{}) (assistant.OwnerPolicy, error) {
		return s.loadPolicy()
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/PublishEvent", "", nil, func(_ context.Context, ev events.Event) (map[string]any, error) {
		published, inserted, err := s.deps.PublishEvent(ev)
		return map[string]any{"event": published, "inserted": inserted}, err
	})
	registerRPC(mux, s, auth, "/rpc/v1/deps/TriggerReleaseCheck", "", nil, func(_ context.Context, req struct {
		Reason string `json:"reason"`
	},
	) (map[string]any, error) {
		err := s.deps.TriggerReleaseCheck(req.Reason)
		return map[string]any{"ok": err == nil}, err
	})
	if dlq, ok := any(s.deps).(assistant.DeadEventAccess); ok {
		registerRPC(mux, s, auth, "/rpc/v1/deps/RecordDeadEvent", "", nil, func(_ context.Context, ev events.DeadEvent) (events.DeadEvent, error) {
			return dlq.RecordDeadEvent(ev)
		})
		registerRPC(mux, s, auth, "/rpc/v1/deps/ListDeadEvents", "", nil, func(_ context.Context, f events.DeadEventFilter) ([]events.DeadEvent, error) {
			return dlq.ListDeadEvents(f)
		})
		registerRPC(mux, s, auth, "/rpc/v1/deps/GetDeadEvent", "", nil, func(_ context.Context, req struct {
			ID int64 `json:"id"`
		},
		) (*events.DeadEvent, error) {
			return dlq.GetDeadEvent(req.ID)
		})
		registerRPC(mux, s, auth, "/rpc/v1/deps/MarkDeadEventStatus", "", nil, func(_ context.Context, req struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
			Note   string `json:"note"`
		},
		) (events.DeadEvent, error) {
			return dlq.MarkDeadEventStatus(req.ID, req.Status, req.Note)
		})
		registerRPC(mux, s, auth, "/rpc/v1/deps/GetConsumerCursor", "", nil, func(_ context.Context, req struct {
			ConsumerName string `json:"consumer_name"`
		},
		) (map[string]any, error) {
			cur, found, err := dlq.GetConsumerCursor(req.ConsumerName)
			return map[string]any{"cursor": cur, "found": found}, err
		})
		registerRPC(mux, s, auth, "/rpc/v1/deps/SetConsumerCursor", "", nil, func(_ context.Context, req struct {
			ConsumerName string `json:"consumer_name"`
			LastEventID  int64  `json:"last_event_id"`
		},
		) (map[string]any, error) {
			err := dlq.SetConsumerCursor(req.ConsumerName, req.LastEventID)
			return map[string]any{"ok": err == nil}, err
		})
	}
	registerRPC(mux, s, auth, "/rpc/v1/deps/TriggerPluginUpdateCheck", "", nil, func(_ context.Context, req struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	},
	) (map[string]any, error) {
		err := s.deps.TriggerPluginUpdateCheck(req.Name, req.Reason)
		return map[string]any{"ok": err == nil}, err
	})
}
