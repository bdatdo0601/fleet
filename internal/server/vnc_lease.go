package server

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

const (
	vncServiceName         = "vnc"
	vncAuthModeOIDCSession = "oidc_session"
	vncMinAllowedTTL       = 30 * time.Minute
	vncMaxTTL              = 60 * time.Minute
	vncMaxIdle             = 30 * time.Minute
	vncAgentPingInterval   = 25 * time.Second
)

type vncAgentConn struct {
	device  string
	ws      *ws.WSConn
	writeMu sync.Mutex
}

func (c *vncAgentConn) sendFrame(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.ws.WriteText(raw)
}

func (h *RexHub) registerVNCAgent(device string, conn *vncAgentConn) {
	key := strings.ToLower(strings.TrimSpace(device))
	h.mu.Lock()
	prev := h.vncAgents[key]
	h.vncAgents[key] = conn
	h.mu.Unlock()
	if prev != nil && prev.ws != nil {
		_ = prev.ws.Close()
	}
	go h.ReopenTargetLeases(device, vncServiceName)
}

func (h *RexHub) unregisterVNCAgent(device string, conn *vncAgentConn) {
	key := strings.ToLower(strings.TrimSpace(device))
	h.mu.Lock()
	if h.vncAgents[key] == conn {
		delete(h.vncAgents, key)
	}
	h.mu.Unlock()
}

func (h *RexHub) hasVNCAgent(device string) bool {
	key := strings.ToLower(strings.TrimSpace(device))
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.vncAgents[key] != nil
}

func (h *RexHub) onlineVNCAgents() []string {
	h.mu.Lock()
	out := make([]string, 0, len(h.vncAgents))
	for _, ag := range h.vncAgents {
		out = append(out, ag.device)
	}
	h.mu.Unlock()
	slices.Sort(out)
	return out
}

func (h *RexHub) sendVNCAgentFrame(device string, v any) error {
	key := strings.ToLower(strings.TrimSpace(device))
	h.mu.Lock()
	ag := h.vncAgents[key]
	h.mu.Unlock()
	if ag == nil {
		return fmt.Errorf("vnc-agent offline for %s", device)
	}
	return ag.sendFrame(v)
}

func (h *RexHub) notifyVNCAgentClose(device, leaseID, reason string) {
	_ = h.sendVNCAgentFrame(device, map[string]any{
		"type":     "vnc_lease_close",
		"lease_id": leaseID,
		"reason":   reason,
	})
}

func (h *RexHub) broadcastVNCAgentClose(leaseID, reason string) {
	h.mu.Lock()
	agentsList := make([]*vncAgentConn, 0, len(h.vncAgents))
	for _, ag := range h.vncAgents {
		agentsList = append(agentsList, ag)
	}
	h.mu.Unlock()
	frame := map[string]any{
		"type":     "vnc_lease_close",
		"lease_id": leaseID,
		"reason":   reason,
	}
	for _, ag := range agentsList {
		_ = ag.sendFrame(frame)
	}
}

func registerVNCRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	hub *RexHub,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/node/vnc-agent", route(false, handleNodeVNCAgent(hub)))
	mux.HandleFunc("GET /v1/vnc/leases", route(true, handleVNCListLeases(fleet, hub)))
	mux.HandleFunc("POST /v1/vnc/leases", route(true, handleVNCCreateLease(fleet, hub)))
	mux.HandleFunc("POST /v1/vnc/leases/revoke-all", route(true, handleRexRevokeAll(hub)))
	mux.HandleFunc("DELETE /v1/vnc/leases/{id}", route(true, handleVNCDeleteLease(fleet, hub)))
	mux.HandleFunc("GET /v1/vnc/ws", route(true, handleVNCWebSocket(fleet, hub)))
}

func handleNodeVNCAgent(hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		if hub == nil {
			return &core.FleetError{Msg: "vnc hub unavailable", Status: http.StatusServiceUnavailable}
		}
		if caller == nil || !caller.Active() || strings.EqualFold(caller.Kind, "mobile") {
			return &core.FleetError{Msg: "active non-mobile device required", Status: http.StatusForbidden}
		}
		conn, err := ws.Upgrade(w, r)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		conn.SetPongTimeout(2*vncAgentPingInterval + 15*time.Second)
		ag := &vncAgentConn{device: caller.Name, ws: conn}
		hub.registerVNCAgent(caller.Name, ag)
		defer func() {
			hub.unregisterVNCAgent(caller.Name, ag)
			_ = conn.Close()
		}()
		_ = ag.sendFrame(map[string]any{"type": "hello", "device": caller.Name})

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			t := time.NewTicker(vncAgentPingInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					ag.writeMu.Lock()
					pErr := conn.WritePing([]byte("hb"))
					ag.writeMu.Unlock()
					if pErr != nil {
						cancel()
						_ = conn.Close()
						return
					}
				}
			}
		}()

		for {
			if _, rErr := conn.ReadText(ctx); rErr != nil {
				return nil
			}
		}
	}
}

func handleVNCListLeases(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		leases, err := fleet.Registry.ListActiveLeasesByService(registry.NowISO(), vncServiceName)
		if err != nil {
			return err
		}
		online := []string{}
		endpoints := map[string]vncEndpointInfo{}
		if hub != nil {
			online = hub.onlineVNCAgents()
			endpoints = hub.vncEndpointsSnapshot()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"leases":        leases,
			"online_agents": online,
			"vnc_endpoints": endpoints,
		})
		return nil
	}
}

type createVNCLeaseRequest struct {
	TargetDevice string `json:"target_device"`
	Target       string `json:"target,omitempty"`
	TTLMinutes   int    `json:"ttl_minutes,omitempty"`
	AuthMode     string `json:"auth_mode,omitempty"`
}

func handleVNCCreateLease(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		now := hub.now()
		actor, ok := resolveHumanActor(r, fleet, caller, now)
		if !ok {
			if caller != nil {
				hub.RecordFailedAuth(caller.Name)
			}
			return &core.FleetError{Msg: "verified human identity (OIDC/Passkey or CLI session) required", Status: http.StatusUnauthorized}
		}
		var req createVNCLeaseRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		targetName := cmp.Or(strings.TrimSpace(req.TargetDevice), strings.TrimSpace(req.Target))
		if targetName == "" {
			return &core.FleetError{Msg: "target_device is required", Status: http.StatusBadRequest}
		}
		target, err := fleet.Registry.Get(targetName)
		if err != nil {
			return err
		}
		if target == nil || !target.Active() || strings.EqualFold(target.Kind, "mobile") {
			return &core.FleetError{Msg: "target device not found, revoked, or does not support VNC", Status: http.StatusNotFound}
		}
		if !hub.hasVNCAgent(target.Name) {
			return &core.FleetError{Msg: "target vnc-agent is offline; wait for fleet sync on " + target.Name, Status: http.StatusServiceUnavailable}
		}
		peerIP, _, _, _ := resolvePeerIP(r, fleet.EdgeToken)
		trust := hub.evaluateTrust(caller, target, peerIP, actor, true, now)
		if !trust.Allowed {
			return &core.FleetError{Msg: "vnc lease denied by trust policy", Status: http.StatusForbidden}
		}
		lease, plainToken, err := issueVNCLeaseRecord(fleet, hub, r, caller, target, peerIP, actor, trust, req, now)
		if err != nil {
			return err
		}
		resp := map[string]any{
			"lease":   lease,
			"trust":   trust,
			"ws_path": "/v1/vnc/ws?lease_id=" + url.QueryEscape(lease.ID),
		}
		hub.mu.Lock()
		active := hub.leases[lease.ID]
		hub.mu.Unlock()
		if ep, started := hub.startVNCTCPListener(active, target); started {
			resp["vnc_url"] = ep.VNCURL
			resp["vnc_addr"] = ep.VNCAddr
			resp["vnc_port"] = ep.VNCPort
		}
		if plainToken != "" {
			resp["token"] = plainToken
		}
		writeJSON(w, http.StatusCreated, resp)
		return nil
	}
}

func issueVNCLeaseRecord(
	fleet *core.Fleet,
	hub *RexHub,
	r *http.Request,
	caller, target *registry.Device,
	peerIP string,
	actor humanActor,
	trust core.RexTrustResult,
	req createVNCLeaseRequest,
	now time.Time,
) (registry.RexLease, string, error) {
	maxTTL := min(max(trust.MaxTTL, vncMinAllowedTTL), vncMaxTTL)
	ttl := maxTTL
	if req.TTLMinutes > 0 {
		wanted := time.Duration(req.TTLMinutes) * time.Minute
		if wanted < ttl {
			ttl = wanted
		}
	}
	if ttl <= 0 {
		ttl = vncMinAllowedTTL
	}
	idle := min(max(trust.IdleTimeout, vncMaxIdle), vncMaxIdle, ttl)
	authMode := rexAuthModeBearer
	if strings.EqualFold(strings.TrimSpace(req.AuthMode), vncAuthModeOIDCSession) ||
		strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" {
		authMode = vncAuthModeOIDCSession
	}
	leaseID, err := randomTokenB64(16)
	if err != nil {
		return registry.RexLease{}, "", err
	}
	var plainToken, tokenHash string
	if authMode == rexAuthModeBearer {
		plainToken, err = randomTokenB64(32)
		if err != nil {
			return registry.RexLease{}, "", err
		}
		tokenHash = hashRexToken(plainToken)
	}
	expiresAt := now.Add(ttl).Truncate(time.Second)
	lease := registry.RexLease{
		ID:             leaseID,
		Service:        vncServiceName,
		CallerDevice:   caller.Name,
		CallerIP:       cmp.Or(peerIP, caller.IP),
		CallerSub:      actor.Sub,
		TargetDevice:   target.Name,
		AuthMode:       authMode,
		TokenHash:      tokenHash,
		TrustScore:     trust.Score,
		TrustTier:      trust.Tier,
		TrustFactors:   trust.Factors,
		CreatedAt:      now.Format("2006-01-02T15:04:05+00:00"),
		ExpiresAt:      expiresAt.Format("2006-01-02T15:04:05+00:00"),
		IdleTimeoutSec: int(idle / time.Second),
		LastActivityAt: now.Format("2006-01-02T15:04:05+00:00"),
	}
	priv, _, err := auth.EnsureIdentityKey(fleet.Root)
	if err != nil {
		return registry.RexLease{}, "", err
	}
	ticket, err := auth.SignRexTicket(priv, auth.RexLeaseTicket{
		LeaseID:        lease.ID,
		Service:        vncServiceName,
		TargetDevice:   lease.TargetDevice,
		CallerDevice:   lease.CallerDevice,
		CallerSub:      lease.CallerSub,
		AuthMode:       lease.AuthMode,
		IssuedAt:       now.Unix(),
		ExpiresAt:      expiresAt.Unix(),
		IdleTimeoutSec: lease.IdleTimeoutSec,
	})
	if err != nil {
		return registry.RexLease{}, "", err
	}
	if err := fleet.Registry.CreateRexLease(lease); err != nil {
		return registry.RexLease{}, "", err
	}
	hub.registerLease(lease, expiresAt, idle)
	if err := hub.sendVNCAgentFrame(target.Name, map[string]any{
		"type":             "vnc_lease_open",
		"lease_id":         lease.ID,
		"ticket":           ticket,
		"expires_at":       expiresAt.Unix(),
		"idle_timeout_sec": lease.IdleTimeoutSec,
	}); err != nil {
		hub.revokeLease(lease.ID, "agent_offline", "vnc.lease_revoked")
		return registry.RexLease{}, "", &core.FleetError{Msg: err.Error(), Status: http.StatusServiceUnavailable}
	}
	hub.emitEvent("vnc.lease_granted", "info", target.Name, fmt.Sprintf("VNC lease granted for %s to %s (%s, %d)", target.Name, caller.Name, trust.Tier, trust.Score), map[string]any{
		"lease_id":      lease.ID,
		"service":       vncServiceName,
		"caller_device": lease.CallerDevice,
		"caller_sub":    lease.CallerSub,
		"target_device": lease.TargetDevice,
		"auth_mode":     lease.AuthMode,
		"trust_score":   trust.Score,
		"trust_tier":    trust.Tier,
		"expires_at":    lease.ExpiresAt,
	})
	return lease, plainToken, nil
}

func handleVNCDeleteLease(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			return &core.FleetError{Msg: "missing lease id", Status: http.StatusBadRequest}
		}
		revoked := hub.revokeLease(id, "manual_lock", "vnc.lease_revoked")
		if !revoked {
			if l, err := fleet.Registry.GetRexLease(id); err == nil && l != nil && l.RevokedAt == nil && l.Service == vncServiceName {
				_ = fleet.Registry.RevokeRexLease(id, "manual_lock")
				revoked = true
			}
		}
		if !revoked {
			return &core.FleetError{Msg: "vnc lease not found", Status: http.StatusNotFound}
		}
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": id})
		return nil
	}
}

func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isSameOriginWS(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" {
		return false
	}
	if origin == "" {
		return sfs == "same-origin"
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	return strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
}

func authorizeVNCWS(r *http.Request, fleet *core.Fleet, hub *RexHub, caller *registry.Device, active *activeRexLease, peerIP string, now time.Time) error {
	active.mu.Lock()
	closed := active.closed
	exp := active.expiresAt
	last := active.lastActivity
	idle := active.idleTimeout
	active.mu.Unlock()
	if closed || !strings.EqualFold(active.lease.Service, vncServiceName) {
		return &core.FleetError{Msg: "vnc lease locked", Status: http.StatusForbidden}
	}
	if !now.Before(exp) {
		go hub.revokeLease(active.lease.ID, "expired", "vnc.lease_expired")
		return &core.FleetError{Msg: "vnc lease expired", Status: http.StatusForbidden}
	}
	if idle > 0 && now.Sub(last) > idle {
		go hub.revokeLease(active.lease.ID, "idle_timeout", "vnc.lease_expired")
		return &core.FleetError{Msg: "vnc lease expired", Status: http.StatusForbidden}
	}
	if peerIP != "" && active.lease.CallerIP != "" && active.lease.CallerIP != peerIP {
		return &core.FleetError{Msg: "vnc lease IP mismatch", Status: http.StatusForbidden}
	}
	isBrowser := strings.TrimSpace(r.Header.Get("Origin")) != "" || strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != ""
	if isBrowser {
		if !isSameOriginWS(r) {
			return &core.FleetError{Msg: "cross-origin VNC websocket blocked", Status: http.StatusForbidden}
		}
		if active.lease.AuthMode != vncAuthModeOIDCSession {
			return &core.FleetError{Msg: "vnc lease does not allow browser access", Status: http.StatusForbidden}
		}
		actor, ok := resolveHumanActor(r, fleet, caller, now)
		if !ok || !strings.EqualFold(actor.Sub, active.lease.CallerSub) {
			return &core.FleetError{Msg: "verified human session matching lease owner required", Status: http.StatusForbidden}
		}
		return nil
	}
	if active.lease.AuthMode != rexAuthModeBearer {
		return &core.FleetError{Msg: "vnc lease requires browser session", Status: http.StatusForbidden}
	}
	tok := bearerTokenFromHeader(r)
	tokHash := hashRexToken(tok)
	if tok == "" || len(tokHash) != len(active.lease.TokenHash) ||
		subtle.ConstantTimeCompare([]byte(tokHash), []byte(active.lease.TokenHash)) != 1 {
		return &core.FleetError{Msg: "invalid vnc lease token", Status: http.StatusForbidden}
	}
	return nil
}

func handleVNCWebSocket(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		if hub == nil {
			return &core.FleetError{Msg: "vnc hub unavailable", Status: http.StatusServiceUnavailable}
		}
		leaseID := strings.TrimSpace(r.URL.Query().Get("lease_id"))
		if leaseID == "" {
			return &core.FleetError{Msg: "missing lease_id", Status: http.StatusBadRequest}
		}
		hub.mu.Lock()
		active := hub.leases[leaseID]
		hub.mu.Unlock()
		if active == nil {
			return &core.FleetError{Msg: "vnc lease locked", Status: http.StatusForbidden}
		}
		peerIP, _, _, _ := resolvePeerIP(r, fleet.EdgeToken)
		if err := authorizeVNCWS(r, fleet, hub, caller, active, peerIP, hub.now()); err != nil {
			return err
		}
		stream, err := hub.openTargetStream(r, active)
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadGateway}
		}
		if !active.attachConn(stream) {
			_ = stream.Close()
			return &core.FleetError{Msg: "vnc lease locked", Status: http.StatusForbidden}
		}
		defer func() {
			active.detachConn(stream)
			_ = stream.Close()
		}()

		wsConn, err := ws.UpgradeBinary(w, r, "binary")
		if err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		if !active.attachConn(wsConn) {
			_ = wsConn.Close()
			return nil
		}
		defer func() {
			active.detachConn(wsConn)
			_ = wsConn.Close()
		}()

		done := make(chan struct{}, 2)
		go func() {
			_, _ = io.Copy(wsConn, stream)
			done <- struct{}{}
		}()
		go func() {
			buf := make([]byte, 32*1024)
			for {
				n, rErr := wsConn.Read(buf)
				if n > 0 {
					hub.touchActivity(active)
					if _, wErr := stream.Write(buf[:n]); wErr != nil {
						break
					}
				}
				if rErr != nil {
					break
				}
			}
			done <- struct{}{}
		}()
		<-done
		return nil
	}
}
