package server

import (
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	rexAuthModeBearer        = "bearer_token"
	rexAuthModeIPBoundMobile = "ip_bound_mobile"
	rexFailedAuthWindow      = 15 * time.Minute
	rexRecentRevokeWindow    = 24 * time.Hour
	rexDefaultTunnelTimeout  = 5 * time.Second
	rexPresetDefaultTTL      = 10 * time.Minute
	rexPresetURLWaitTimeout  = 15 * time.Second
)

type activeRexLease struct {
	mu             sync.Mutex
	lease          registry.RexLease
	session        *yamux.Session
	conns          map[net.Conn]struct{}
	lastActivity   time.Time
	expiresAt      time.Time
	idleTimeout    time.Duration
	tunnelReady    chan struct{}
	readyClosed    bool
	lastReopenSent time.Time
	closed         bool
	closeOnce      sync.Once
	timer          *time.Timer
	vncListener    net.Listener
	vncURL         string
	vncAddr        string
	vncPort        int
}

func (a *activeRexLease) markTunnelReady() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.readyClosed {
		a.readyClosed = true
		close(a.tunnelReady)
	}
}

func (a *activeRexLease) attachConn(c net.Conn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return false
	}
	a.conns[c] = struct{}{}
	return true
}

func (a *activeRexLease) detachConn(c net.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.conns, c)
}

func (a *activeRexLease) closeAll() {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		if a.timer != nil {
			a.timer.Stop()
		}
		if !a.readyClosed {
			a.readyClosed = true
			close(a.tunnelReady)
		}
		sess := a.session
		a.session = nil
		ln := a.vncListener
		a.vncListener = nil
		conns := make([]net.Conn, 0, len(a.conns))
		for c := range a.conns {
			conns = append(conns, c)
		}
		clear(a.conns)
		a.mu.Unlock()

		if ln != nil {
			_ = ln.Close()
		}
		for _, c := range conns {
			_ = c.Close()
		}
		if sess != nil {
			_ = sess.Close()
		}
	})
}

type pendingAuthPreset struct {
	mu       sync.Mutex
	id       string
	target   string
	preset   string
	sub      string
	status   string
	authURL  string
	message  string
	errMsg   string
	expires  time.Time
	urlReady chan struct{}
	urlOnce  sync.Once
}

// RexHub tracks active Rex leases, yamux tunnels, and CLI auth preset handshakes.
type RexHub struct {
	fleet *core.Fleet

	mu            sync.Mutex
	leases        map[string]*activeRexLease
	byTarget      map[string]map[string]*activeRexLease
	vncAgents     map[string]*vncAgentConn
	presets       map[string]*pendingAuthPreset
	failedAuth    map[string][]time.Time
	revokedRecent map[string]time.Time

	nowFn               func() time.Time
	tunnelAcceptTimeout time.Duration
	vncTCPBindHost      string
	roamingChecker      func(peerIP string, caller *registry.Device) (homeLAN, confirmedRoaming bool)
	targetPolicyCaps    func(target string) (maxTTL, maxIdle time.Duration, policyOK bool)
}

// NewRexHub constructs a RexHub bound to fleet and restores unexpired active leases from SQLite.
func NewRexHub(fleet *core.Fleet) *RexHub {
	h := &RexHub{
		fleet:               fleet,
		leases:              map[string]*activeRexLease{},
		byTarget:            map[string]map[string]*activeRexLease{},
		vncAgents:           map[string]*vncAgentConn{},
		presets:             map[string]*pendingAuthPreset{},
		failedAuth:          map[string][]time.Time{},
		revokedRecent:       map[string]time.Time{},
		nowFn:               func() time.Time { return time.Now().UTC() },
		tunnelAcceptTimeout: rexDefaultTunnelTimeout,
	}
	h.RestoreActiveLeases()
	return h
}

func (h *RexHub) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

// RecordFailedAuth records a failed authentication event for adaptive trust scoring.
func (h *RexHub) RecordFailedAuth(device string) {
	key := strings.ToLower(strings.TrimSpace(device))
	if key == "" {
		return
	}
	now := h.now()
	cutoff := now.Add(-rexFailedAuthWindow)
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.failedAuth[key]
	kept := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	h.failedAuth[key] = append(kept, now)
}

func (h *RexHub) failedAuthCount(device string, now time.Time) int {
	key := strings.ToLower(strings.TrimSpace(device))
	cutoff := now.Add(-rexFailedAuthWindow)
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, ts := range h.failedAuth[key] {
		if ts.After(cutoff) {
			n++
		}
	}
	return n
}

// RecordDeviceRevoked records a recent revocation and terminates active leases and VNC agents involving device.
func (h *RexHub) RecordDeviceRevoked(device string) {
	key := strings.ToLower(strings.TrimSpace(device))
	if key == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	h.revokedRecent[key] = now
	var toClose []string
	for id, a := range h.leases {
		if strings.EqualFold(a.lease.CallerDevice, key) || strings.EqualFold(a.lease.TargetDevice, key) {
			toClose = append(toClose, id)
		}
	}
	ag := h.vncAgents[key]
	delete(h.vncAgents, key)
	h.mu.Unlock()
	for _, id := range toClose {
		h.revokeLease(id, "device_revoked", "rex.lease_revoked")
		h.broadcastVNCAgentClose(id, "device_revoked")
	}
	if ag != nil {
		_ = ag.sendFrame(map[string]any{
			"type":     "vnc_lease_close",
			"lease_id": "",
			"reason":   "device_revoked",
		})
		if ag.ws != nil {
			_ = ag.ws.Close()
		}
	}
	if h.fleet != nil && h.fleet.Registry != nil {
		_, _ = h.fleet.Registry.RevokeRexLeasesForDevice(device, "device_revoked")
	}
}

func (h *RexHub) wasRevokedRecently(device string, now time.Time) bool {
	key := strings.ToLower(strings.TrimSpace(device))
	h.mu.Lock()
	defer h.mu.Unlock()
	ts, ok := h.revokedRecent[key]
	return ok && now.Sub(ts) <= rexRecentRevokeWindow
}

// Close shuts down all active Rex tunnels and clears in-memory state.
func (h *RexHub) Close() {
	h.mu.Lock()
	active := make([]*activeRexLease, 0, len(h.leases))
	for _, a := range h.leases {
		active = append(active, a)
	}
	vncAgents := make([]*vncAgentConn, 0, len(h.vncAgents))
	for _, ag := range h.vncAgents {
		vncAgents = append(vncAgents, ag)
	}
	clear(h.leases)
	clear(h.byTarget)
	clear(h.presets)
	clear(h.failedAuth)
	clear(h.revokedRecent)
	clear(h.vncAgents)
	h.mu.Unlock()
	for _, a := range active {
		a.closeAll()
	}
	for _, ag := range vncAgents {
		if ag.ws != nil {
			_ = ag.ws.Close()
		}
	}
}

// HandleAuthPresetResult records a cli_auth_preset_result frame from a node.
func (h *RexHub) HandleAuthPresetResult(res agents.AuthPresetResultFrame) {
	if res.Status == "expiring" {
		h.emitEvent("cli.auth_expiring", "warn", res.Preset, cmp.Or(res.Message, "CLI credentials expiring soon"), map[string]any{
			"preset":  res.Preset,
			"message": res.Message,
		})
		return
	}
	if strings.TrimSpace(res.ID) == "" {
		return
	}
	h.mu.Lock()
	p := h.presets[res.ID]
	h.mu.Unlock()
	if p == nil {
		return
	}
	p.mu.Lock()
	p.status = res.Status
	if res.AuthURL != "" {
		p.authURL = res.AuthURL
		p.urlOnce.Do(func() { close(p.urlReady) })
	}
	if res.Message != "" {
		p.message = res.Message
	}
	if res.Error != "" {
		p.errMsg = res.Error
		p.urlOnce.Do(func() { close(p.urlReady) })
	}
	p.mu.Unlock()
}

func (h *RexHub) emitEvent(evType, sev, subject, title string, payload map[string]any) {
	if h.fleet == nil || h.fleet.Events == nil {
		return
	}
	_, _, _ = h.fleet.Events.Publish(events.Event{
		Type:      evType,
		Severity:  sev,
		Source:    "rex",
		Subject:   subject,
		DedupeKey: fmt.Sprintf("%s:%s:%d", evType, subject, h.now().UnixNano()),
		Title:     title,
		Payload:   payload,
	})
}

func randomTokenB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashRexToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

type humanActor struct {
	Sub               string
	AMR               []string
	ACR               string
	AuthTime          time.Time
	RecentOIDCSession bool
	Via               string
}

func resolveHumanActor(r *http.Request, fleet *core.Fleet, caller *registry.Device, now time.Time) (humanActor, bool) {
	if fleet == nil {
		return humanActor{}, false
	}
	_, pub, err := auth.LoadIdentityKey(fleet.Root)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return humanActor{}, false
	}
	if claims, ok := verifyHumanIdentity(r, fleet, caller, pub, now); ok {
		var authTime time.Time
		if claims.AuthTime > 0 {
			authTime = time.Unix(claims.AuthTime, 0).UTC()
		}
		recent := !authTime.IsZero() && now.Sub(authTime) <= 4*time.Hour
		return humanActor{
			Sub:               claims.Sub,
			AMR:               claims.AMR,
			ACR:               claims.ACR,
			AuthTime:          authTime,
			RecentOIDCSession: recent,
			Via:               "oidc",
		}, true
	}
	if tok := strings.TrimSpace(r.Header.Get(auth.HeaderCLISession)); tok != "" {
		devName := ""
		if caller != nil {
			devName = caller.Name
		}
		if cliClaims, vErr := auth.VerifyCLISessionToken(tok, pub, devName, fleet.CurrentRevocationEpoch(), now); vErr == nil {
			authTime := time.Unix(cliClaims.IssuedAt, 0).UTC()
			recent := now.Sub(authTime) <= 4*time.Hour
			return humanActor{
				Sub:               cliClaims.Subject,
				AMR:               []string{"passkey"},
				AuthTime:          authTime,
				RecentOIDCSession: recent,
				Via:               "cli_session",
			}, true
		}
	}
	return humanActor{}, false
}

func isMobileAdminDevice(d *registry.Device) bool {
	return d != nil && (strings.EqualFold(d.Grp, "mobile-admin") || (strings.EqualFold(d.Kind, "mobile") && strings.EqualFold(d.Grp, "admin")))
}

func (h *RexHub) evaluateTrust(caller, target *registry.Device, peerIP string, actor humanActor, hasHuman bool, now time.Time) core.RexTrustResult {
	var in core.RexTrustInput
	in.HasHumanIdentity = hasHuman
	in.Now = now
	if hasHuman {
		in.AMR = actor.AMR
		in.ACR = actor.ACR
		in.AuthTime = actor.AuthTime
		in.RecentOIDCSession = actor.RecentOIDCSession
	}
	if caller != nil {
		in.CallerGroup = caller.Grp
		if isMobileAdminDevice(caller) {
			in.CallerGroup = "mobile-admin"
		}
		in.CallerRevoked = !caller.Active()
		in.CallerVersionCurrent = caller.Active() && (caller.ClientVersion == nil || *caller.ClientVersion != "")
		in.RecentFailedAuthCount = h.failedAuthCount(caller.Name, now)
		in.DeviceRevokedRecent = h.wasRevokedRecently(caller.Name, now)
	}
	if h.roamingChecker != nil {
		in.HomeLAN, in.ConfirmedRoaming = h.roamingChecker(peerIP, caller)
	}
	if target != nil {
		in.TargetIsLighthouse = strings.EqualFold(target.Kind, "lighthouse") || strings.EqualFold(target.Grp, "lighthouse")
		in.TargetHealthy = target.Active()
		in.TargetPolicyOK = true
		if h.fleet != nil && h.fleet.Broker != nil {
			if hello, online := h.fleet.Broker.NodeHelloFor(target.Name); online {
				in.TargetHealthy = true
				in.TargetPolicyOK = hello.PolicyOK
			}
		}
		if h.targetPolicyCaps != nil {
			maxTTL, maxIdle, ok := h.targetPolicyCaps(target.Name)
			in.TargetMaxTTL = maxTTL
			in.TargetMaxIdle = maxIdle
			if !ok {
				in.TargetPolicyOK = false
			}
		}
	}
	return core.EvaluateRexTrust(in)
}

func (h *RexHub) registerLease(l registry.RexLease, expiresAt time.Time, idleTimeout time.Duration) {
	now := h.now()
	a := &activeRexLease{
		lease:          l,
		conns:          map[net.Conn]struct{}{},
		lastActivity:   now,
		expiresAt:      expiresAt,
		idleTimeout:    idleTimeout,
		tunnelReady:    make(chan struct{}),
		lastReopenSent: now,
	}
	targetKey := strings.ToLower(strings.TrimSpace(l.TargetDevice))
	h.mu.Lock()
	h.leases[l.ID] = a
	if h.byTarget[targetKey] == nil {
		h.byTarget[targetKey] = map[string]*activeRexLease{}
	}
	h.byTarget[targetKey][l.ID] = a
	h.mu.Unlock()

	delay := max(time.Until(expiresAt), 0)
	a.mu.Lock()
	if !a.closed {
		a.timer = time.AfterFunc(delay, func() {
			h.revokeLease(l.ID, "expired", "rex.lease_expired")
		})
	}
	a.mu.Unlock()
}

func (h *RexHub) revokeLease(leaseID, reason, eventType string) bool {
	h.mu.Lock()
	a := h.leases[leaseID]
	if a == nil {
		h.mu.Unlock()
		return false
	}
	delete(h.leases, leaseID)
	targetKey := strings.ToLower(strings.TrimSpace(a.lease.TargetDevice))
	if m := h.byTarget[targetKey]; m != nil {
		delete(m, leaseID)
		if len(m) == 0 {
			delete(h.byTarget, targetKey)
		}
	}
	h.mu.Unlock()

	a.closeAll()
	if h.fleet != nil && h.fleet.Registry != nil {
		_ = h.fleet.Registry.RevokeRexLease(leaseID, reason)
	}
	if a.lease.Service == vncServiceName {
		h.notifyVNCAgentClose(a.lease.TargetDevice, leaseID, reason)
	}
	if h.fleet != nil && h.fleet.Broker != nil {
		closeFrame := agents.NodeFrame{
			Type: "rex_lease_close",
			RexLeaseClose: &agents.RexLeaseCloseFrame{
				LeaseID: leaseID,
				Reason:  reason,
			},
		}
		_ = h.fleet.Broker.SendFrame(a.lease.TargetDevice, closeFrame)
		if a.lease.CallerDevice != "" && !strings.EqualFold(a.lease.CallerDevice, a.lease.TargetDevice) {
			_ = h.fleet.Broker.SendFrame(a.lease.CallerDevice, closeFrame)
		}
	}
	h.emitEvent(eventType, "info", a.lease.TargetDevice, fmt.Sprintf("Rex lease %s on %s (%s)", strings.TrimPrefix(eventType, "rex.lease_"), a.lease.TargetDevice, reason), map[string]any{
		"lease_id":      leaseID,
		"caller_device": a.lease.CallerDevice,
		"caller_sub":    a.lease.CallerSub,
		"target_device": a.lease.TargetDevice,
		"trust_score":   a.lease.TrustScore,
		"trust_tier":    a.lease.TrustTier,
		"reason":        reason,
	})
	return true
}

// RevokeAll immediately terminates every active Rex lease and broadcasts lockdown to all nodes.
func (h *RexHub) RevokeAll(reason string) int {
	h.mu.Lock()
	active := make([]*activeRexLease, 0, len(h.leases))
	for _, a := range h.leases {
		active = append(active, a)
	}
	clear(h.leases)
	clear(h.byTarget)
	h.mu.Unlock()

	for _, a := range active {
		a.closeAll()
	}
	revoked := len(active)
	if h.fleet != nil && h.fleet.Registry != nil {
		if n, err := h.fleet.Registry.RevokeAllRexLeases(reason); err == nil && int(n) > revoked {
			revoked = int(n)
		}
	}
	h.broadcastVNCAgentClose("*", reason)
	if h.fleet != nil && h.fleet.Broker != nil {
		h.fleet.Broker.BroadcastFrame(agents.NodeFrame{
			Type: "rex_lease_close",
			RexLeaseClose: &agents.RexLeaseCloseFrame{
				LeaseID: "*",
				Reason:  reason,
			},
		})
	}
	h.emitEvent("rex.lockdown_all", "warn", "fleet", fmt.Sprintf("Locked all Rex leases (%d revoked, %s)", revoked, reason), map[string]any{
		"revoked": revoked,
		"reason":  reason,
	})
	return revoked
}

func (h *RexHub) rexURLForTarget(target string) string {
	domain := ""
	if h.fleet != nil {
		if cfg, err := h.fleet.TLSConfig(); err == nil && cfg != nil && cfg.Domain != "" {
			domain = cfg.Domain
		}
	}
	if domain == "" {
		return ""
	}
	return fmt.Sprintf("https://rex-%s.%s", strings.ToLower(strings.TrimSpace(target)), domain)
}

// RegisterRexRoutes mounts the Passkey-gated Rex lease, auth-preset, and node tunnel endpoints.
func RegisterRexRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	hub *RexHub,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/rex/trust", route(true, handleRexTrust(fleet, hub)))
	mux.HandleFunc("GET /v1/rex/leases", route(true, handleRexListLeases(fleet)))
	mux.HandleFunc("POST /v1/rex/leases", route(true, handleRexCreateLease(fleet, hub)))
	mux.HandleFunc("POST /v1/rex/leases/revoke-all", route(true, handleRexRevokeAll(hub)))
	mux.HandleFunc("DELETE /v1/rex/leases/{id}", route(true, handleRexDeleteLease(fleet, hub)))
	mux.HandleFunc("POST /v1/rex/auth-preset", route(true, handleRexAuthPresetCreate(fleet, hub)))
	mux.HandleFunc("POST /v1/rex/auth-preset/{id}/code", route(true, handleRexAuthPresetCode(fleet, hub)))
	mux.HandleFunc("GET /v1/node/rex-tunnel", route(false, handleNodeRexTunnel(hub)))
	registerVNCRoutes(mux, fleet, hub, route)
}

func handleRexRevokeAll(hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		revoked := hub.RevokeAll("lockdown_all")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
		return nil
	}
}

func handleRexTrust(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		targetName := strings.TrimSpace(r.URL.Query().Get("target"))
		if targetName == "" {
			return &core.FleetError{Msg: "missing target query parameter", Status: http.StatusBadRequest}
		}
		target, err := fleet.Registry.Get(targetName)
		if err != nil {
			return err
		}
		if target == nil || !target.Active() {
			return &core.FleetError{Msg: "target device not found or revoked", Status: http.StatusNotFound}
		}
		now := hub.now()
		actor, hasHuman := resolveHumanActor(r, fleet, caller, now)
		peerIP, _, _, _ := resolvePeerIP(r, fleet.EdgeToken)
		res := hub.evaluateTrust(caller, target, peerIP, actor, hasHuman, now)
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func handleRexListLeases(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		leases, err := fleet.Registry.ListActiveLeasesByService(registry.NowISO(), "rex")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"leases": leases})
		return nil
	}
}

type createRexLeaseRequest struct {
	TargetDevice string `json:"target_device"`
	Target       string `json:"target,omitempty"`
	TTLMinutes   int    `json:"ttl_minutes,omitempty"`
	AuthMode     string `json:"auth_mode,omitempty"`
}

func handleRexCreateLease(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		now := hub.now()
		actor, ok := resolveHumanActor(r, fleet, caller, now)
		if !ok {
			if caller != nil {
				hub.RecordFailedAuth(caller.Name)
			}
			return &core.FleetError{Msg: "verified human identity (OIDC/Passkey or CLI session) required", Status: http.StatusUnauthorized}
		}
		var req createRexLeaseRequest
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
		if target == nil || !target.Active() {
			return &core.FleetError{Msg: "target device not found or revoked", Status: http.StatusNotFound}
		}
		peerIP, _, _, _ := resolvePeerIP(r, fleet.EdgeToken)
		trust := hub.evaluateTrust(caller, target, peerIP, actor, true, now)
		if !trust.Allowed {
			return &core.FleetError{Msg: "rex lease denied by trust policy", Status: http.StatusForbidden}
		}
		lease, plainToken, err := issueRexLeaseRecord(fleet, hub, caller, target, peerIP, actor, trust, req, now)
		if err != nil {
			return err
		}
		resp := map[string]any{
			"lease":   lease,
			"trust":   trust,
			"rex_url": hub.rexURLForTarget(target.Name),
		}
		if plainToken != "" {
			resp["token"] = plainToken
		}
		writeJSON(w, http.StatusCreated, resp)
		return nil
	}
}

func issueRexLeaseRecord(
	fleet *core.Fleet,
	hub *RexHub,
	caller, target *registry.Device,
	peerIP string,
	actor humanActor,
	trust core.RexTrustResult,
	req createRexLeaseRequest,
	now time.Time,
) (registry.RexLease, string, error) {
	ttl := trust.MaxTTL
	if req.TTLMinutes > 0 {
		wanted := time.Duration(req.TTLMinutes) * time.Minute
		if wanted < ttl {
			ttl = wanted
		}
	}
	idle := min(trust.IdleTimeout, ttl)
	authMode := rexAuthModeBearer
	if isMobileAdminDevice(caller) && req.AuthMode != rexAuthModeBearer {
		authMode = rexAuthModeIPBoundMobile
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
	if fleet.Broker != nil {
		_ = fleet.Broker.SendFrame(target.Name, agents.NodeFrame{
			Type: "rex_lease_open",
			RexLeaseOpen: &agents.RexLeaseOpenFrame{
				LeaseID:        lease.ID,
				Ticket:         ticket,
				ExpiresAt:      expiresAt.Unix(),
				IdleTimeoutSec: lease.IdleTimeoutSec,
			},
		})
	}
	hub.emitEvent("rex.lease_granted", "info", target.Name, fmt.Sprintf("Rex lease granted for %s to %s (%s, %d)", target.Name, caller.Name, trust.Tier, trust.Score), map[string]any{
		"lease_id":      lease.ID,
		"caller_device": lease.CallerDevice,
		"caller_sub":    lease.CallerSub,
		"target_device": lease.TargetDevice,
		"auth_mode":     lease.AuthMode,
		"trust_score":   trust.Score,
		"trust_tier":    trust.Tier,
		"trust_factors": trust.Factors,
		"expires_at":    lease.ExpiresAt,
	})
	return lease, plainToken, nil
}

func handleRexDeleteLease(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			return &core.FleetError{Msg: "missing lease id", Status: http.StatusBadRequest}
		}
		revoked := hub.revokeLease(id, "manual_lock", "rex.lease_revoked")
		if !revoked {
			if l, err := fleet.Registry.GetRexLease(id); err == nil && l != nil && l.RevokedAt == nil {
				_ = fleet.Registry.RevokeRexLease(id, "manual_lock")
				revoked = true
			}
		}
		if !revoked {
			return &core.FleetError{Msg: "lease not found", Status: http.StatusNotFound}
		}
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": id})
		return nil
	}
}

type authPresetRequest struct {
	TargetDevice string `json:"target_device"`
	Preset       string `json:"preset"`
}

func handleRexAuthPresetCreate(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		now := hub.now()
		actor, ok := resolveHumanActor(r, fleet, caller, now)
		if !ok {
			if caller != nil {
				hub.RecordFailedAuth(caller.Name)
			}
			return &core.FleetError{Msg: "verified human identity required", Status: http.StatusUnauthorized}
		}
		var req authPresetRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		targetName := strings.TrimSpace(req.TargetDevice)
		preset := strings.ToLower(strings.TrimSpace(req.Preset))
		if targetName == "" || preset == "" {
			return &core.FleetError{Msg: "target_device and preset are required", Status: http.StatusBadRequest}
		}
		target, err := fleet.Registry.Get(targetName)
		if err != nil {
			return err
		}
		if target == nil || !target.Active() {
			return &core.FleetError{Msg: "target device not found or revoked", Status: http.StatusNotFound}
		}
		id, err := randomTokenB64(12)
		if err != nil {
			return err
		}
		exp := now.Add(rexPresetDefaultTTL)
		priv, _, err := auth.EnsureIdentityKey(fleet.Root)
		if err != nil {
			return err
		}
		ticket, err := auth.SignAuthPresetTicket(priv, auth.AuthPresetTicket{
			ID:           id,
			TargetDevice: target.Name,
			CallerDevice: caller.Name,
			CallerSub:    actor.Sub,
			Preset:       preset,
			IssuedAt:     now.Unix(),
			ExpiresAt:    exp.Unix(),
		})
		if err != nil {
			return err
		}
		p := &pendingAuthPreset{
			id:       id,
			target:   target.Name,
			preset:   preset,
			sub:      actor.Sub,
			status:   "pending",
			expires:  exp,
			urlReady: make(chan struct{}),
		}
		hub.mu.Lock()
		for k, existing := range hub.presets {
			if now.After(existing.expires) {
				delete(hub.presets, k)
			}
		}
		hub.presets[id] = p
		hub.mu.Unlock()

		if fleet.Broker == nil {
			hub.mu.Lock()
			delete(hub.presets, id)
			hub.mu.Unlock()
			return &core.FleetError{Msg: "node broker unavailable", Status: http.StatusServiceUnavailable}
		}
		if err := fleet.Broker.SendFrame(target.Name, agents.NodeFrame{
			Type: "cli_auth_preset",
			AuthPresetReq: &agents.AuthPresetReqFrame{
				ID:        id,
				Ticket:    ticket,
				Preset:    preset,
				ExpiresAt: exp.Unix(),
			},
		}); err != nil {
			hub.mu.Lock()
			delete(hub.presets, id)
			hub.mu.Unlock()
			return &core.FleetError{Msg: "target node offline: " + err.Error(), Status: http.StatusServiceUnavailable}
		}

		waitTimer := time.NewTimer(rexPresetURLWaitTimeout)
		select {
		case <-p.urlReady:
			waitTimer.Stop()
		case <-waitTimer.C:
		case <-r.Context().Done():
			waitTimer.Stop()
		}
		p.mu.Lock()
		out := map[string]any{
			"id":            p.id,
			"target_device": p.target,
			"preset":        p.preset,
			"status":        p.status,
			"auth_url":      p.authURL,
			"expires_at":    p.expires.UTC().Format("2006-01-02T15:04:05+00:00"),
		}
		if p.errMsg != "" {
			out["error"] = p.errMsg
		}
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, out)
		return nil
	}
}

func handleRexAuthPresetCode(fleet *core.Fleet, hub *RexHub) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		now := hub.now()
		if _, ok := resolveHumanActor(r, fleet, caller, now); !ok {
			return &core.FleetError{Msg: "verified human identity required", Status: http.StatusUnauthorized}
		}
		id := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			Code string `json:"code"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Code) == "" {
			return &core.FleetError{Msg: "code is required", Status: http.StatusBadRequest}
		}
		hub.mu.Lock()
		for k, existing := range hub.presets {
			if now.After(existing.expires) {
				delete(hub.presets, k)
			}
		}
		p := hub.presets[id]
		hub.mu.Unlock()
		if p == nil || now.After(p.expires) {
			return &core.FleetError{Msg: "auth preset session not found or expired", Status: http.StatusNotFound}
		}
		if fleet.Broker == nil {
			return &core.FleetError{Msg: "node broker unavailable", Status: http.StatusServiceUnavailable}
		}
		if err := fleet.Broker.SendFrame(p.target, agents.NodeFrame{
			Type:           "cli_auth_preset_code",
			AuthPresetCode: &agents.AuthPresetCodeFrame{ID: id, Code: strings.TrimSpace(req.Code)},
		}); err != nil {
			return &core.FleetError{Msg: "failed to deliver code to node: " + err.Error(), Status: http.StatusServiceUnavailable}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
		return nil
	}
}
