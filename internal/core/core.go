// Package core implements lighthouse-side operations on the device registry and agent hub.
package core

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

// WrongPassphraseMsg matches the Python error message inspected by `fleet` passphrase retry logic.
const WrongPassphraseMsg = "wrong CA passphrase (the one set during `fleet init`)"

// FleetError represents a caller-level error with an HTTP status code.
type FleetError struct {
	Msg    string
	Status int
}

func (e *FleetError) Error() string { return e.Msg }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *FleetError) HTTPStatus() int { return e.Status }

func newFleetErr(msg string, status int) *FleetError {
	if status == 0 {
		status = 400
	}
	return &FleetError{Msg: msg, Status: status}
}

// SyncResult is returned by GET /v1/sync.
type SyncResult struct {
	Name      string  `json:"name"`
	IP        string  `json:"ip"`
	Kind      string  `json:"kind"`
	CA        string  `json:"ca"`
	Cert      string  `json:"cert"`
	Config    *string `json:"config"`
	DNSDomain string  `json:"dns_domain,omitempty"`
	// ReleaseManifest, ReleaseSignature, and ReleaseMLDSASignature relay the CI-signed release verbatim.
	// Clients verify the signatures themselves against their compiled-in trust anchor; the lighthouse is only a mirror.
	ReleaseManifest       string `json:"release_manifest,omitempty"`
	ReleaseSignature      string `json:"release_signature,omitempty"`
	ReleaseMLDSASignature string `json:"release_mldsa_signature,omitempty"`
	BinaryVersion         string `json:"binary_version,omitempty"`
	IdentityJWKS          string `json:"identity_jwks,omitempty"`
	AuthIssuer            string `json:"auth_issuer,omitempty"`
	SSHUserCAPub          string `json:"ssh_user_ca_pub,omitempty"`
	HubIdentityPub        string `json:"hub_identity_pub,omitempty"`
}

// LighthouseInfo describes the lighthouse endpoint for mobile devices.
type LighthouseInfo struct {
	IP         string   `json:"ip"`
	Address    string   `json:"address"`
	LANAddress string   `json:"lan_address,omitempty"`
	DNSDomain  string   `json:"dns_domain,omitempty"`
	Blocklist  []string `json:"blocklist,omitempty"`
}

// ApproveResult is returned by POST /v1/approve and POST /v1/set-group.
type ApproveResult struct {
	Name          string          `json:"name"`
	IP            string          `json:"ip"`
	Kind          string          `json:"kind"`
	Group         string          `json:"group"`
	Profile       string          `json:"profile"`
	CA            string          `json:"ca"`
	Cert          string          `json:"cert"`
	CAID          string          `json:"ca_id"`
	NotAfter      string          `json:"not_after"`
	Config        *string         `json:"config,omitempty"`
	API           string          `json:"api,omitempty"`
	ResponseBlock string          `json:"response_block,omitempty"`
	Lighthouse    *LighthouseInfo `json:"lighthouse,omitempty"`
	CertQRDataURI string          `json:"cert_qr_data_uri,omitempty"`
	CAQRDataURI   string          `json:"ca_qr_data_uri,omitempty"`
}

// CAInfo holds metadata about the fleet's Certificate Authority.
type CAInfo struct {
	CAID        string `json:"ca_id"`
	Fingerprint string `json:"fingerprint"`
	NotAfter    string `json:"not_after"`
}

// DecodedJoinBlock represents a parsed join request block or Mobile Nebula public key.
type DecodedJoinBlock struct {
	Kind            string `json:"kind"`
	Name            string `json:"name,omitempty"`
	Pubkey          string `json:"pubkey"`
	RequestID       string `json:"request_id"`
	Existing        bool   `json:"existing"`
	ExistingIP      string `json:"existing_ip,omitempty"`
	ExistingGroup   string `json:"existing_group,omitempty"`
	ExistingRevoked bool   `json:"existing_revoked,omitempty"`
}

// DeviceItem is one entry in GET /v1/devices.
type DeviceItem struct {
	Name          string   `json:"name"`
	IP            string   `json:"ip"`
	Kind          string   `json:"kind"`
	Group         string   `json:"group"`
	Profile       string   `json:"profile"`
	Tags          []string `json:"tags,omitempty"`
	NotAfter      string   `json:"not_after"`
	LastSeen      *string  `json:"last_seen"`
	RevokedAt     *string  `json:"revoked_at"`
	ClientVersion *string  `json:"client_version"`
	NebulaVersion *string  `json:"nebula_version,omitempty"`
}

// InitOpts configures Fleet.Initialize.
type InitOpts struct {
	Root             string
	Name             string
	Host             string
	Port             int
	LanIP            string
	Passphrase       string
	LighthousePubkey string
}

// ApproveOpts configures Fleet.Approve.
type ApproveOpts struct {
	Name       string `json:"name"`
	Pubkey     string `json:"pubkey"`
	Kind       string `json:"kind"`
	Group      string `json:"group"`
	Profile    string `json:"profile"`
	Passphrase string `json:"passphrase"`
	Replace    bool   `json:"replace"`
}

// Fleet coordinates CA keys, the device registry, the agent session hub, shared memory, and plugins.
type Fleet struct {
	Root                    string
	CAKey                   string
	CACrt                   string
	AgentConfigPath         string
	Registry                *registry.Registry
	Agents                  *agents.Hub
	Broker                  *agents.NodeBroker
	Memory                  *memory.Store
	Curator                 *memory.Curator
	Embedder                *memory.Embedder
	Events                  *events.Bus
	PluginWebhooks          *PluginWebhookDispatcher
	PluginStreams           *PluginStreamIngester
	MachineCache            *telemetry.MachineSnapshotCache
	EdgeToken               string
	AdminToken              string
	StrictLoopbackEdgeToken bool
	OnAgentProgress         func(agents.Session)
	OnAgentAttention        func(source, id, state string)
	OnDeviceRevoked         func(name string, epoch uint64)
	OnSyncNeeded            func(SyncPushEvent)
	OnPluginUpdateCheck     func(name, reason string) (triggered bool, cooldownRemaining time.Duration, err error)
	// ReleaseAnchor overrides the compiled-in release trust anchor (tests only); nil uses release.TrustedAnchor().
	ReleaseAnchor *release.TrustAnchor
	// ReleaseDir overrides paths.ReleaseDir() (tests only); empty uses paths.ReleaseDir().
	ReleaseDir         string
	approveMu          sync.Mutex
	revEpochMu         sync.Mutex
	releaseCheckMu     sync.Mutex
	lastReleaseCheckAt time.Time
	nowFn              func() time.Time
	spawnLocksMu       sync.Mutex
	spawnLocks         map[string]*spawnKeyLock
	dupKillMu          sync.Mutex
	dupKilling         map[string]bool
	spawnRPCTimeout    time.Duration
	IdentifyOverride   func(peerIP string) *registry.Device // optional hook for tests
}

// OpenRegistryOnly opens only fleet.db (without agents, memory, events, or assistant DBs).
// Use this from lightweight lighthouse CLI commands (such as ddns/tls) so they do not contend
// with or mutate live daemon state in other SQLite databases.
func OpenRegistryOnly(root string) (*Fleet, error) {
	if root == "" {
		root = paths.StateDir()
	}
	reg, err := registry.Open(filepath.Join(root, "fleet.db"))
	if err != nil {
		return nil, err
	}
	return &Fleet{
		Root:            root,
		CAKey:           filepath.Join(root, "ca.key"),
		CACrt:           filepath.Join(root, "ca.crt"),
		AgentConfigPath: filepath.Join(root, "agents.json"),
		Registry:        reg,
		Broker:          agents.NewNodeBroker(),
	}, nil
}

// Open opens an existing fleet state directory (or creates the DBs if missing).
func Open(root string) (*Fleet, error) {
	if root == "" {
		root = paths.StateDir()
	}
	reg, err := registry.Open(filepath.Join(root, "fleet.db"))
	if err != nil {
		return nil, err
	}
	hub, err := agents.Open(filepath.Join(root, "agents.db"))
	if err != nil {
		_ = reg.Close()
		return nil, err
	}
	mem, err := memory.Open(filepath.Join(root, "memory.db"))
	if err != nil {
		_ = hub.Close()
		_ = reg.Close()
		return nil, err
	}
	evBus, err := events.Open(filepath.Join(root, "events.db"))
	if err != nil {
		_ = mem.Close()
		_ = hub.Close()
		_ = reg.Close()
		return nil, err
	}
	curator := memory.NewCurator(mem, filepath.Join(root, "curator.json"))
	embedder := memory.NewEmbedder(mem, filepath.Join(root, "embed.json"))
	curator.SetTrustedDeviceFunc(func(device string) bool { return isTrustedAdminDevice(reg, device) })
	mem.SetQueryEmbedder(embedder.QueryEmbedFunc())
	f := &Fleet{
		Root:            root,
		CAKey:           filepath.Join(root, "ca.key"),
		CACrt:           filepath.Join(root, "ca.crt"),
		AgentConfigPath: filepath.Join(root, "agents.json"),
		Registry:        reg,
		Agents:          hub,
		Broker:          agents.NewNodeBroker(),
		Memory:          mem,
		Curator:         curator,
		Embedder:        embedder,
		Events:          evBus,
		PluginWebhooks:  NewPluginWebhookDispatcher(evBus, root, nil),
		MachineCache:    telemetry.NewMachineSnapshotCache(),
	}
	f.PluginStreams = NewPluginStreamIngester(f)
	f.wireEvents()
	f.backfillPathsOnce()
	return f, nil
}

func (f *Fleet) backfillPathsOnce() {
	if f.Registry == nil || f.Agents == nil {
		return
	}
	if v, ok, err := f.Registry.Setting("paths_backfilled"); err != nil || (ok && v == "1") {
		return
	}
	if cfg, err := agents.LoadRoutingConfig(f.AgentConfigPath); err == nil {
		for dev, dc := range cfg.Devices {
			if dc.WorkspaceDir != "" {
				_ = f.Agents.RecordPath(dev, dc.WorkspaceDir, "", "agent_config", false)
			}
		}
	}
	_ = f.Registry.SetSetting("paths_backfilled", "1")
}

// Initialize creates the CA, registry, and lighthouse entry in opts.Root.
func Initialize(opts InitOpts) (*Fleet, error) {
	lhName := cmp.Or(strings.TrimSpace(opts.Name), "lighthouse")
	if !paths.NamePattern.MatchString(lhName) {
		return nil, newFleetErr(fmt.Sprintf("invalid lighthouse name %q (must match %s)", lhName, paths.NamePattern.String()), 400)
	}
	root := opts.Root
	if root == "" {
		root = paths.StateDir()
	}
	dbPath := filepath.Join(root, "fleet.db")
	if _, err := os.Stat(dbPath); err == nil {
		return nil, newFleetErr(fmt.Sprintf("%s already exists; this fleet is initialised", dbPath), 400)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return nil, err
	}
	caKey := filepath.Join(root, "ca.key")
	caCrt := filepath.Join(root, "ca.crt")
	cleanupFiles := func() {
		for _, base := range []string{"ca.key", "ca.crt", "fleet.db", "agents.db", "events.db", "memory.db", "assistant.db"} {
			p := filepath.Join(root, base)
			_ = os.Remove(p)
			if strings.HasSuffix(base, ".db") {
				_ = os.Remove(p + "-wal")
				_ = os.Remove(p + "-shm")
			}
		}
		_ = os.RemoveAll(filepath.Join(root, "assistant-vault"))
	}
	if err := pki.CreateCA(caKey, caCrt, opts.Passphrase, "fleet"); err != nil {
		cleanupFiles()
		return nil, err
	}
	if err := os.Chmod(caKey, 0o600); err != nil {
		cleanupFiles()
		return nil, err
	}
	f, err := Open(root)
	if err != nil {
		cleanupFiles()
		return nil, err
	}
	cleanup := func(err error) (*Fleet, error) {
		_ = f.Close()
		cleanupFiles()
		return nil, err
	}
	if err := os.Chmod(dbPath, 0o600); err != nil {
		return cleanup(err)
	}
	if err := f.Registry.SetSetting("lighthouse_host", opts.Host); err != nil {
		return cleanup(err)
	}
	if err := f.Registry.SetSetting("lighthouse_port", strconv.Itoa(opts.Port)); err != nil {
		return cleanup(err)
	}
	if opts.LanIP != "" {
		if err := f.Registry.SetSetting("lighthouse_lan_ip", opts.LanIP); err != nil {
			return cleanup(err)
		}
	}
	cert, err := f.sign(opts.LighthousePubkey, lhName, paths.LighthouseIP, "lighthouse", opts.Passphrase, 0)
	if err != nil {
		return cleanup(err)
	}
	meta, err := pki.Info(cert)
	if err != nil {
		return cleanup(err)
	}
	if err := f.Registry.Add(registry.AddParams{
		Name:        lhName,
		IP:          paths.LighthouseIP,
		Kind:        "lighthouse",
		Grp:         "lighthouse",
		Pubkey:      opts.LighthousePubkey,
		Cert:        cert,
		Fingerprint: meta.Fingerprint,
		NotAfter:    meta.NotAfter,
	}); err != nil {
		return cleanup(err)
	}
	return f, nil
}

// Close stops background workers and closes underlying SQLite databases.
func (f *Fleet) Close() error {
	dropEdgeStateHub(f)
	var errs []error
	if f.Curator != nil {
		f.Curator.Stop()
	}
	if f.Embedder != nil {
		f.Embedder.Stop()
	}
	if f.PluginWebhooks != nil {
		f.PluginWebhooks.Stop()
	}
	if f.PluginStreams != nil {
		f.PluginStreams.Stop()
	}
	if f.Registry != nil {
		if err := f.Registry.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if f.Agents != nil {
		if err := f.Agents.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if f.Memory != nil {
		if err := f.Memory.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if f.Events != nil {
		if err := f.Events.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Settings returns persisted lighthouse configuration settings.
func (f *Fleet) Settings() (map[string]string, error) {
	out := map[string]string{}
	for _, k := range []string{"lighthouse_host", "lighthouse_port", "lighthouse_lan_ip", "tls_domain", "tls_enforced", "ssh_vnc_disabled"} {
		v, ok, err := f.Registry.Setting(k)
		if err != nil {
			return nil, err
		}
		if ok {
			out[k] = v
		}
	}
	return out, nil
}

// Identify resolves the calling device from peerIP (loopback -> lighthouse; mesh IP -> active device).
func (f *Fleet) Identify(peerIP string) (*registry.Device, error) {
	if f.IdentifyOverride != nil {
		return f.IdentifyOverride(peerIP), nil
	}
	addr, err := netip.ParseAddr(peerIP)
	if err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() {
			return f.Registry.Lighthouse()
		}
		meshPrefix, pErr := netip.ParsePrefix(paths.MeshCIDR)
		if pErr != nil {
			return nil, pErr
		}
		if meshPrefix.Contains(addr) {
			dev, bErr := f.Registry.ByIP(addr.String())
			if bErr != nil {
				return nil, bErr
			}
			if dev != nil && dev.Active() {
				return dev, nil
			}
		}
	}
	return nil, nil
}

// IsAdmin reports whether dev is authorized to perform admin actions.
// Includes new machine-role groups (workstation, mobile-admin) alongside legacy admin.
func IsAdmin(dev *registry.Device) bool {
	if dev == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(dev.Grp)) {
	case "admin", "lighthouse", "workstation", "mobile-admin":
		return true
	}
	return false
}

// IsHumanAdminEligible reports whether dev may hold a human-lane admin session (OIDC / CLI session).
func IsHumanAdminEligible(dev *registry.Device) bool {
	return dev != nil && dev.Active() && IsAdmin(dev)
}

// IsWatchDevice reports whether dev belongs to the restricted mobile-watch group.
func IsWatchDevice(dev *registry.Device) bool {
	return dev != nil && dev.Active() && strings.EqualFold(strings.TrimSpace(dev.Grp), "mobile-watch")
}

// IsTrustedAdminDevice reports whether name is an active admin or lighthouse device.
func (f *Fleet) IsTrustedAdminDevice(name string) bool {
	return f != nil && isTrustedAdminDevice(f.Registry, name)
}

// isTrustedAdminDevice reports whether name is an active admin or lighthouse device in reg.
// Unknown devices, lookup errors, and a nil registry are untrusted (fail closed).
func isTrustedAdminDevice(reg *registry.Registry, name string) bool {
	if reg == nil || strings.TrimSpace(name) == "" {
		return false
	}
	dev, err := reg.Get(name)
	return err == nil && dev != nil && dev.Active() && IsAdmin(dev)
}

// IsPersonalDevice reports whether dev is active and holds a personal trust profile.
func IsPersonalDevice(dev *registry.Device) bool {
	return dev != nil && dev.Active() && (dev.Kind == "lighthouse" || dev.Profile == "personal")
}

func (f *Fleet) releaseDir() string {
	return cmp.Or(f.ReleaseDir, paths.ReleaseDir())
}

// ReadRelease loads and re-verifies the signed release published in f.releaseDir().
// It returns nil when nothing is published yet.
func (f *Fleet) ReadRelease() (*release.Published, error) {
	return release.ReadPublished(f.releaseDir(), f.ReleaseAnchor)
}

// BinaryForPlatform returns the path, SHA-256 hex, and version for osName/archName if published.
func (f *Fleet) BinaryForPlatform(osName, archName string) (string, string, string, error) {
	if osName != "darwin" && osName != "linux" {
		return "", "", "", newFleetErr(fmt.Sprintf("unsupported os %q", osName), 400)
	}
	if archName != "arm64" && archName != "amd64" {
		return "", "", "", newFleetErr(fmt.Sprintf("unsupported arch %q", archName), 400)
	}
	pub, err := f.ReadRelease()
	if err != nil {
		return "", "", "", err
	}
	if pub == nil || pub.Manifest == nil {
		return "", "", "", newFleetErr("no signed release published on lighthouse", 404)
	}
	m := pub.Manifest
	key := release.FleetArtifactKey(osName, archName)
	entry, ok := m.Artifact(key)
	if !ok {
		return "", "", "", newFleetErr(fmt.Sprintf("no published binary for %s", key), 404)
	}
	binPath := filepath.Join(f.releaseDir(), entry.File)
	if info, err := os.Stat(binPath); err != nil || info.IsDir() {
		return "", "", "", newFleetErr(fmt.Sprintf("binary artifact missing for %s", key), 404)
	}
	return binPath, entry.SHA256, "go/" + m.ShortCommit(), nil
}

// Sync records device check-in and returns its CA, cert, rendered config, and optional binary metadata.
func (f *Fleet) Sync(dev *registry.Device, clientVersion, osName, archName string) (SyncResult, error) {
	if err := f.Registry.Touch(dev.Name, clientVersion); err != nil {
		return SyncResult{}, err
	}
	caPEM, err := f.CAPem()
	if err != nil {
		return SyncResult{}, err
	}
	cfg, err := f.ConfigFor(dev)
	if err != nil {
		return SyncResult{}, err
	}
	res := SyncResult{
		Name:   dev.Name,
		IP:     dev.IP,
		Kind:   dev.Kind,
		CA:     caPEM,
		Cert:   dev.Cert,
		Config: cfg,
	}
	if tlsCfg, tErr := f.TLSConfig(); tErr == nil && tlsCfg != nil && tlsCfg.Domain != "" && tlsCfg.PrivateDNS {
		res.DNSDomain = tlsCfg.Domain
	}
	if osName != "" && archName != "" {
		if _, _, ver, err := f.BinaryForPlatform(osName, archName); err == nil {
			res.BinaryVersion = ver
			if pub, rErr := f.ReadRelease(); rErr == nil && pub != nil && len(pub.ManifestBytes) > 0 {
				res.ReleaseManifest = string(pub.ManifestBytes)
				res.ReleaseSignature = pub.Signature
				res.ReleaseMLDSASignature = pub.MLDSASignature
			}
		}
	}
	f.PopulateSyncAuth(&res)
	return res, nil
}
