package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

// NodeBundleFunc fetches tag-filtered skill bundles and tool catalog entries for a node.
type NodeBundleFunc func(ctx context.Context, tags []string, isPersonal bool) (NodeBundleResult, error)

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

func effectiveNodeTags(deviceTags, localFilter []string) []string {
	normDev, _ := registry.NormalizeDeviceTags(deviceTags)
	if len(localFilter) == 0 {
		return normDev
	}
	normFilter, _ := registry.NormalizeDeviceTags(localFilter)
	filterSet := make(map[string]bool, len(normFilter))
	for _, t := range normFilter {
		filterSet[t] = true
	}
	var out []string
	for _, t := range normDev {
		if filterSet[t] {
			out = append(out, t)
		}
	}
	return out
}

func hashSkillBundles(skills []agents.SkillBundle) string {
	sorted := slices.Clone(skills)
	slices.SortFunc(sorted, func(a, b agents.SkillBundle) int {
		return strings.Compare(a.Name, b.Name)
	})
	h := sha256.New()
	for _, s := range sorted {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%v\x00%v\n", s.Name, s.Delivery, s.SHA256, strings.Join(s.MissingMCPs, ","), s.Repos, s.LocalMCPServers)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashToolCatalog(tools []agents.ToolCatalogEntry) string {
	sorted := slices.Clone(tools)
	slices.SortFunc(sorted, func(a, b agents.ToolCatalogEntry) int {
		return strings.Compare(a.FullName, b.FullName)
	})
	b, _ := json.Marshal(sorted)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func populateWelcomeSyncMeta(fleet *core.Fleet, w *agents.NodeWelcome) {
	if fleet == nil || w == nil {
		return
	}
	w.SyncEpoch = fleet.CurrentSyncEpoch()
	if pub, err := fleet.ReadRelease(); err == nil && pub != nil && pub.Manifest != nil {
		w.ReleaseSeq = pub.Manifest.Seq
	}
}

func filterPeerSummariesForDevice(dev *registry.Device, peers []agents.PeerSummary) []agents.PeerSummary {
	if core.IsAdmin(dev) || len(peers) == 0 {
		return peers
	}
	devName := ""
	if dev != nil {
		devName = dev.Name
	}
	filtered := make([]agents.PeerSummary, 0, len(peers))
	for _, p := range peers {
		if p.Device == devName {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

func buildNodeWelcome(ctx context.Context, fleet *core.Fleet, bundleFn NodeBundleFunc, dev *registry.Device, hello agents.NodeHello) agents.NodeWelcome {
	var devTags []string
	prof := "work"
	if dev != nil {
		devTags = dev.Tags
		prof = dev.Profile
	}
	effTags := effectiveNodeTags(devTags, hello.LocalTagFilter)
	isPersonal := core.IsPersonalDevice(dev)

	var bundle NodeBundleResult
	if bundleFn != nil {
		bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var bErr error
		bundle, bErr = bundleFn(bCtx, effTags, isPersonal)
		cancel()
		if bErr != nil {
			welcome := agents.NodeWelcome{
				Device:            hello.Device,
				Profile:           prof,
				EffectiveTags:     effTags,
				SkillManifestHash: hello.SkillManifestHash,
				SkillsChanged:     false,
				CatalogHash:       hello.CatalogHash,
				CatalogChanged:    false,
			}
			if fleet != nil && fleet.Agents != nil {
				welcome.Peers = filterPeerSummariesForDevice(dev, fleet.Agents.PeerSummaries())
			}
			populateWelcomeSyncMeta(fleet, &welcome)
			return welcome
		}
	}
	skillHash := hashSkillBundles(bundle.Skills)
	catalogHash := hashToolCatalog(bundle.Tools)

	welcome := agents.NodeWelcome{
		Device:            hello.Device,
		Profile:           prof,
		EffectiveTags:     effTags,
		SkillManifestHash: skillHash,
		SkillsChanged:     hello.SkillManifestHash == "" || hello.SkillManifestHash != skillHash,
		CatalogHash:       catalogHash,
		CatalogChanged:    hello.CatalogHash == "" || hello.CatalogHash != catalogHash,
	}
	if welcome.SkillsChanged {
		welcome.Skills = bundle.Skills
	}
	if welcome.CatalogChanged {
		welcome.Tools = bundle.Tools
	}
	if fleet != nil && fleet.Agents != nil {
		welcome.Peers = filterPeerSummariesForDevice(dev, fleet.Agents.PeerSummaries())
	}
	populateWelcomeSyncMeta(fleet, &welcome)
	return welcome
}

func pushNodeSync(ctx context.Context, fleet *core.Fleet, bundleFn NodeBundleFunc, device string) {
	if fleet == nil || fleet.Broker == nil || fleet.Registry == nil || bundleFn == nil {
		return
	}
	hello, online := fleet.Broker.NodeHelloFor(device)
	if !online {
		return
	}
	dev, err := fleet.Registry.Get(device)
	if err != nil || dev == nil {
		return
	}
	effTags := effectiveNodeTags(dev.Tags, hello.LocalTagFilter)
	isPersonal := core.IsPersonalDevice(dev)
	bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	bundle, err := bundleFn(bCtx, effTags, isPersonal)
	cancel()
	if err != nil {
		return
	}
	skillHash := hashSkillBundles(bundle.Skills)
	catalogHash := hashToolCatalog(bundle.Tools)
	_ = fleet.Broker.SendFrame(device, agents.NodeFrame{
		Type: "skills_delta",
		SkillsDelta: &agents.NodeSkillsDelta{
			EffectiveTags:     effTags,
			SkillManifestHash: skillHash,
			Skills:            bundle.Skills,
		},
	})
	_ = fleet.Broker.SendFrame(device, agents.NodeFrame{
		Type: "catalog_delta",
		CatalogDelta: &agents.NodeCatalogDelta{
			EffectiveTags: effTags,
			CatalogHash:   catalogHash,
			Tools:         bundle.Tools,
		},
	})
}

func pushAllOnlineNodes(ctx context.Context, fleet *core.Fleet, bundleFn NodeBundleFunc) {
	if fleet == nil || fleet.Broker == nil {
		return
	}
	for dev := range fleet.Broker.OnlineDevices() {
		pushNodeSync(ctx, fleet, bundleFn, dev)
	}
}

func handleNodeHello(ctx context.Context, fleet *core.Fleet, bundleFn NodeBundleFunc, caller *registry.Device, device string, conn *ws.WSConn, rawHello agents.NodeHello) {
	hello := rawHello
	hello.Device = device
	if hello.NebulaVersion != "" && fleet.Registry != nil {
		_ = fleet.Registry.SetNebulaVersion(device, hello.NebulaVersion)
	}
	var connEpoch uint64
	if fleet.Broker != nil {
		connEpoch = fleet.Broker.Register(device, conn, hello)
	}
	_ = fleet.Agents.UpsertNode(hello, true)
	if fleet.Agents != nil {
		_, _, _ = fleet.Agents.ClearDeviceHealthIssues(device, "node_disconnected", "node_not_loaded", "node_socket_dead")
	}
	if fleet.Broker == nil {
		return
	}
	dev := caller
	if fleet.Registry != nil {
		if fresh, err := fleet.Registry.Get(device); err == nil && fresh != nil {
			dev = fresh
		}
	}
	welcome := buildNodeWelcome(ctx, fleet, bundleFn, dev, hello)
	welcome.ConnEpoch = connEpoch
	if fleet.Agents != nil {
		if unread, err := fleet.Agents.ListUnreadPeerInbox(device); err == nil && len(unread) > 0 {
			welcome.PeerInbox = unread
		}
	}
	_ = fleet.Broker.SendFrame(device, agents.NodeFrame{
		Type:      "welcome",
		ConnEpoch: connEpoch,
		Welcome:   &welcome,
	})
}

func handleNodeHeartbeat(fleet *core.Fleet, device string, hb *agents.NodeHeartbeat) {
	if hb == nil {
		return
	}
	_ = fleet.Agents.TouchDeviceSessions(device, hb.RawIDs)
	if hb.Machine == nil {
		return
	}
	sample := *hb.Machine
	sample.Device = device
	if fleet.MachineCache != nil {
		fleet.MachineCache.Update(sample)
	}
	observability.DefaultHose(fleet.Root).RecordMachineSample(sample)
}

func handleAuthPresetResultFrame(res *agents.AuthPresetResultFrame, rexHubs []*RexHub) {
	if res == nil {
		return
	}
	for _, h := range rexHubs {
		if h != nil {
			h.HandleAuthPresetResult(*res)
			return
		}
	}
}

func handleNodeFrame(ctx context.Context, fleet *core.Fleet, bundleFn NodeBundleFunc, caller *registry.Device, device string, conn *ws.WSConn, frame agents.NodeFrame, rexHubs ...*RexHub) {
	if frame.Type != "hello" && fleet.Broker != nil && !fleet.Broker.IsActiveConn(device, conn, frame.ConnEpoch) {
		return
	}
	switch frame.Type {
	case "hello":
		if frame.Hello != nil {
			handleNodeHello(ctx, fleet, bundleFn, caller, device, conn, *frame.Hello)
			if len(rexHubs) > 0 && rexHubs[0] != nil {
				go rexHubs[0].ReopenTargetLeases(device, "rex")
			}
		}
	case "snapshot":
		if frame.Snapshot != nil {
			_ = fleet.Agents.ApplyNodeSnapshot(device, *frame.Snapshot)
			reconcileSnapshotDuplicates(ctx, fleet, device, frame.Snapshot)
		}
	case "heartbeat":
		handleNodeHeartbeat(fleet, device, frame.Heartbeat)
	case "event":
		if frame.Event != nil {
			if sess, aErr := fleet.Agents.ApplyNodeEvent(device, *frame.Event); aErr == nil {
				fleet.ReconcileDuplicateSpawn(ctx, sess)
			}
		}
	case "peer_inbox_ack":
		if frame.PeerInboxAck != nil && fleet.Agents != nil {
			_ = fleet.Agents.AckPeerInbox(device, frame.PeerInboxAck.IDs)
		}
	case "rpc_resp":
		if frame.RPCResp != nil && fleet.Broker != nil {
			fleet.Broker.HandleRPCResponse(*frame.RPCResp)
		}
	case "cli_auth_preset_result":
		handleAuthPresetResultFrame(frame.AuthPresetResult, rexHubs)
	}
}

const (
	defaultNodeWSPingInterval = 25 * time.Second
	defaultNodeWSPongTimeout  = 75 * time.Second
)

type nodeWSConfig struct {
	maxPreHello     int
	preHelloTimeout time.Duration
	pingInterval    time.Duration
	pongTimeout     time.Duration
	wsWG            *sync.WaitGroup
	rexHub          *RexHub
}

func registerNodeWSRoute(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bundleFn NodeBundleFunc,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
	wsWG *sync.WaitGroup,
	rexHubs ...*RexHub,
) {
	var rexHub *RexHub
	for _, h := range rexHubs {
		if h != nil {
			rexHub = h
			break
		}
	}
	registerNodeWSRouteWithConfig(mux, fleet, bundleFn, route, nodeWSConfig{
		maxPreHello:     maxPreHelloNodeWSConns,
		preHelloTimeout: nodeWSPreHelloTimeout,
		pingInterval:    defaultNodeWSPingInterval,
		pongTimeout:     defaultNodeWSPongTimeout,
		wsWG:            wsWG,
		rexHub:          rexHub,
	})
}

func startNodeWSPingLoop(ctx context.Context, conn *ws.WSConn, interval time.Duration, wg *sync.WaitGroup) {
	if interval <= 0 {
		return
	}
	wg.Go(func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := conn.WritePing([]byte("fleet-hub")); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	})
}

func registerNodeWSRouteWithConfig(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bundleFn NodeBundleFunc,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
	cfg nodeWSConfig,
) {
	preHelloSem := make(chan struct{}, cfg.maxPreHello)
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
		if cfg.wsWG != nil {
			cfg.wsWG.Add(1)
			defer cfg.wsWG.Done()
		}
		var pingWG sync.WaitGroup
		pingCtx, cancelPing := context.WithCancel(r.Context())
		defer func() {
			_ = conn.Close()
			cancelPing()
			pingWG.Wait()
		}()

		device := caller.Name
		defer func() {
			if fleet.Broker != nil && fleet.Broker.Unregister(device, conn) {
				_ = fleet.Agents.MarkNodeOffline(device)
			}
		}()

		helloCtx, cancelHello := context.WithTimeout(r.Context(), cfg.preHelloTimeout)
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
				if !helloDone {
					return nil
				}
				continue
			}
			if !helloDone && (frame.Type != "hello" || frame.Hello == nil) {
				return nil
			}
			if !helloDone && frame.Hello.ProtocolVersion < agents.ProtocolVersionV3 {
				return nil
			}
			handleNodeFrame(r.Context(), fleet, bundleFn, caller, device, conn, frame, cfg.rexHub)
			if !helloDone && frame.Type == "hello" && frame.Hello != nil {
				helloDone = true
				cancelHello()
				releasePreHello()
				if cfg.pongTimeout > 0 {
					conn.SetPongTimeout(cfg.pongTimeout)
				}
				startNodeWSPingLoop(pingCtx, conn, cfg.pingInterval, &pingWG)
			}
		}
	}))
}
