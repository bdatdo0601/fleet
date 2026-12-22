package core

import (
	"strconv"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

const (
	settingRevocationEpoch = "revocation_epoch"
	settingSyncEpoch       = "sync_epoch"
)

type edgeStateHub struct {
	mu   sync.Mutex
	subs map[uint64]chan struct{}
	next uint64
}

var edgeHubRegistry sync.Map // *Fleet -> *edgeStateHub

func getEdgeStateHub(f *Fleet) *edgeStateHub {
	if f == nil {
		return nil
	}
	if v, ok := edgeHubRegistry.Load(f); ok {
		return v.(*edgeStateHub)
	}
	h := &edgeStateHub{subs: make(map[uint64]chan struct{})}
	actual, _ := edgeHubRegistry.LoadOrStore(f, h)
	return actual.(*edgeStateHub)
}

func dropEdgeStateHub(f *Fleet) {
	if f == nil {
		return
	}
	if v, ok := edgeHubRegistry.LoadAndDelete(f); ok {
		h := v.(*edgeStateHub)
		h.mu.Lock()
		for id, ch := range h.subs {
			close(ch)
			delete(h.subs, id)
		}
		h.mu.Unlock()
	}
}

// SubscribeEdgeState returns a buffered notification channel that fires when device/auth edge state changes.
func (f *Fleet) SubscribeEdgeState() (<-chan struct{}, func()) {
	h := getEdgeStateHub(f)
	if h == nil {
		ch := make(chan struct{})
		close(ch)
		return ch, func() {}
	}
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.next++
	id := h.next
	h.subs[id] = ch
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if cur, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(cur)
		}
		h.mu.Unlock()
	}
}

// NotifyEdgeStateChanged wakes all active `fleet edge` SSE subscribers immediately.
func (f *Fleet) NotifyEdgeStateChanged() {
	h := getEdgeStateHub(f)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// CurrentRevocationEpoch returns the monotonic revocation epoch persisted in SQLite settings.
func (f *Fleet) CurrentRevocationEpoch() uint64 {
	return f.currentUint64Setting(settingRevocationEpoch)
}

// BumpRevocationEpoch atomically increments and persists the fleet revocation epoch.
func (f *Fleet) BumpRevocationEpoch() uint64 {
	return f.bumpUint64Setting(settingRevocationEpoch)
}

// CurrentSyncEpoch returns the monotonic sync epoch persisted in SQLite settings.
func (f *Fleet) CurrentSyncEpoch() uint64 {
	return f.currentUint64Setting(settingSyncEpoch)
}

// BumpSyncEpoch atomically increments and persists the fleet sync epoch.
func (f *Fleet) BumpSyncEpoch() uint64 {
	return f.bumpUint64Setting(settingSyncEpoch)
}

func (f *Fleet) currentUint64Setting(key string) uint64 {
	if f == nil || f.Registry == nil {
		return 0
	}
	raw, ok, err := f.Registry.Setting(key)
	if err != nil || !ok {
		return 0
	}
	n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (f *Fleet) bumpUint64Setting(key string) uint64 {
	if f == nil || f.Registry == nil {
		return 0
	}
	f.revEpochMu.Lock()
	defer f.revEpochMu.Unlock()
	next := f.currentUint64Setting(key) + 1
	_ = f.Registry.SetSetting(key, strconv.FormatUint(next, 10))
	return next
}

// BuildEdgeActiveDevices returns active mesh devices keyed by IP and admin IPs for `fleet edge`.
func (f *Fleet) BuildEdgeActiveDevices() (active map[string]tlsdns.EdgeDeviceInfo, adminIPs []string, err error) {
	if f == nil || f.Registry == nil {
		return nil, nil, nil
	}
	devs, err := f.Registry.Devices()
	if err != nil {
		return nil, nil, err
	}
	active = make(map[string]tlsdns.EdgeDeviceInfo, len(devs))
	for i := range devs {
		d := &devs[i]
		ip := strings.TrimSpace(d.IP)
		if !d.Active() || ip == "" {
			continue
		}
		certID := strings.TrimSpace(d.Fingerprint)
		if len(certID) > 12 {
			certID = certID[:12]
		}
		active[ip] = tlsdns.EdgeDeviceInfo{
			Name:    d.Name,
			IP:      ip,
			Group:   d.Grp,
			Profile: d.Profile,
			Tags:    append([]string(nil), d.Tags...),
			CertID:  certID,
		}
		if IsAdmin(d) {
			adminIPs = append(adminIPs, ip)
		}
	}
	return active, adminIPs, nil
}

// PopulateSyncAuth attaches core auth JWKS, issuer, Hub identity pubkey, and SSH CA public key to SyncResult.
func (f *Fleet) PopulateSyncAuth(res *SyncResult) {
	if f == nil || res == nil || strings.TrimSpace(f.Root) == "" {
		return
	}
	if _, pub, kErr := auth.LoadIdentityKey(f.Root); kErr == nil {
		res.HubIdentityPub = auth.EncodePublicKeyBase64(pub)
		if cfg, err := auth.LoadConfig(f.Root); err == nil && cfg.Enabled {
			res.AuthIssuer = cfg.Issuer
			if jwks, jErr := auth.BuildJWKS(pub); jErr == nil {
				res.IdentityJWKS = string(jwks)
			}
		}
	} else if cfg, err := auth.LoadConfig(f.Root); err == nil && cfg.Enabled {
		res.AuthIssuer = cfg.Issuer
	}
	if caPub := auth.LoadSSHCAPub(f.Root); caPub != "" {
		res.SSHUserCAPub = caPub
	}
}
