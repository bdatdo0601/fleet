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
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/ddns"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/render"
	"github.com/bdatdo0601/fleet/internal/slacker"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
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
}

// LighthouseInfo describes the lighthouse endpoint for mobile devices.
type LighthouseInfo struct {
	IP         string `json:"ip"`
	Address    string `json:"address"`
	LANAddress string `json:"lan_address,omitempty"`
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

// Fleet coordinates CA keys, the device registry, the agent session hub, shared memory, and Slacker.
type Fleet struct {
	Root              string
	CAKey             string
	CACrt             string
	AgentConfigPath   string
	SlackerConfigPath string
	Registry          *registry.Registry
	Agents            *agents.Hub
	Broker            *agents.NodeBroker
	Memory            *memory.Store
	Curator           *memory.Curator
	Embedder          *memory.Embedder
	Slacker           *slacker.Store
	SlackClient       *slacker.SlackClient
	Events            *events.Bus
	PluginWebhooks    *PluginWebhookDispatcher
	EdgeToken         string
	AdminToken        string
	OnAgentProgress   func(agents.Session)
	OnAgentAttention  func(source, id, state string)
	// ReleaseAnchor overrides the compiled-in release trust anchor (tests only); nil uses release.TrustedAnchor().
	ReleaseAnchor *release.TrustAnchor
	// ReleaseDir overrides paths.ReleaseDir() (tests only); empty uses paths.ReleaseDir().
	ReleaseDir       string
	approveMu        sync.Mutex
	spawnLocksMu     sync.Mutex
	spawnLocks       map[string]*spawnKeyLock
	dupKillMu        sync.Mutex
	dupKilling       map[string]bool
	spawnRPCTimeout  time.Duration
	IdentifyOverride func(peerIP string) *registry.Device // optional hook for tests
}

// OpenRegistryOnly opens only fleet.db (without agents, memory, slacker, events, or assistant DBs).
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
		Root:              root,
		CAKey:             filepath.Join(root, "ca.key"),
		CACrt:             filepath.Join(root, "ca.crt"),
		AgentConfigPath:   filepath.Join(root, "agents.json"),
		SlackerConfigPath: filepath.Join(root, "slacker.json"),
		Registry:          reg,
		Broker:            agents.NewNodeBroker(),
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
	slk, err := slacker.Open(filepath.Join(root, "slacker.db"))
	if err != nil {
		_ = mem.Close()
		_ = hub.Close()
		_ = reg.Close()
		return nil, err
	}
	evBus, err := events.Open(filepath.Join(root, "events.db"))
	if err != nil {
		_ = slk.Close()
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
		Root:              root,
		CAKey:             filepath.Join(root, "ca.key"),
		CACrt:             filepath.Join(root, "ca.crt"),
		AgentConfigPath:   filepath.Join(root, "agents.json"),
		SlackerConfigPath: filepath.Join(root, "slacker.json"),
		Registry:          reg,
		Agents:            hub,
		Broker:            agents.NewNodeBroker(),
		Memory:            mem,
		Curator:           curator,
		Embedder:          embedder,
		Slacker:           slk,
		Events:            evBus,
		PluginWebhooks:    NewPluginWebhookDispatcher(evBus, root, nil),
	}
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
	if cfg, err := slacker.LoadConfig(f.SlackerConfigPath); err == nil {
		if rCfg, rErr := agents.LoadRoutingConfig(f.AgentConfigPath); rErr == nil {
			for _, ch := range cfg.Channels {
				for _, dev := range rCfg.EffectiveDevices(slacker.EffectiveChannelDevices(ch)) {
					if resolved, pErr := rCfg.ResolveRepoPath(dev, ch.RepoPath); pErr == nil && resolved != "" {
						_ = f.Agents.RecordPath(dev, resolved, agents.RepoNameFromPath(resolved), "slacker_config", false)
					}
				}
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
		for _, base := range []string{"ca.key", "ca.crt", "fleet.db", "agents.db", "memory.db", "slacker.db", "assistant.db"} {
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
	if f.Slacker != nil {
		if err := f.Slacker.Close(); err != nil {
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
	for _, k := range []string{"lighthouse_host", "lighthouse_port", "lighthouse_lan_ip", "tls_domain"} {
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

// TLSConfig loads the stored TLS + private mesh DNS configuration, or nil if unconfigured.
func (f *Fleet) TLSConfig() (*tlsdns.Config, error) {
	domain, ok, err := f.Registry.Setting("tls_domain")
	if err != nil || !ok || domain == "" {
		return nil, err
	}
	get := func(key string) (string, error) {
		v, _, gErr := f.Registry.Setting(key)
		return v, gErr
	}
	zoneID, err := get("tls_zone_id")
	if err != nil {
		return nil, err
	}
	profile, err := get("tls_profile")
	if err != nil {
		return nil, err
	}
	email, err := get("tls_email")
	if err != nil {
		return nil, err
	}
	nsRaw, err := get("tls_nameservers")
	if err != nil {
		return nil, err
	}
	pubAStr, err := get("tls_public_a")
	if err != nil {
		return nil, err
	}
	privDNSStr, err := get("tls_private_dns")
	if err != nil {
		return nil, err
	}
	stagingStr, err := get("tls_staging")
	if err != nil {
		return nil, err
	}
	var ns []string
	if nsRaw != "" {
		ns = strings.Split(nsRaw, ",")
	}
	return &tlsdns.Config{
		Domain:      domain,
		ZoneID:      zoneID,
		Profile:     profile,
		Email:       email,
		Nameservers: ns,
		PublicA:     pubAStr != "false",
		PrivateDNS:  privDNSStr != "false",
		Staging:     stagingStr == "true",
	}, nil
}

// SetTLS persists TLS + private mesh DNS settings in fleet.db.
func (f *Fleet) SetTLS(cfg tlsdns.Config) error {
	return f.Registry.SetSettings(map[string]string{
		"tls_domain":      cfg.Domain,
		"tls_zone_id":     cfg.ZoneID,
		"tls_profile":     cfg.Profile,
		"tls_email":       cfg.Email,
		"tls_nameservers": strings.Join(cfg.Nameservers, ","),
		"tls_public_a":    strconv.FormatBool(cfg.PublicA),
		"tls_private_dns": strconv.FormatBool(cfg.PrivateDNS),
		"tls_staging":     strconv.FormatBool(cfg.Staging),
	})
}

// ClearTLS disables TLS + private mesh DNS configuration in fleet.db.
func (f *Fleet) ClearTLS() error {
	return f.Registry.SetSettings(map[string]string{
		"tls_domain":      "",
		"tls_zone_id":     "",
		"tls_profile":     "",
		"tls_email":       "",
		"tls_nameservers": "",
		"tls_public_a":    "",
		"tls_private_dns": "",
		"tls_staging":     "",
	})
}

// DNSRecords builds the authoritative private mesh DNS snapshot from active devices in fleet.db.
func (f *Fleet) DNSRecords() (tlsdns.DNSSnapshot, error) {
	cfg, err := f.TLSConfig()
	if err != nil {
		return tlsdns.DNSSnapshot{}, err
	}
	if cfg == nil || cfg.Domain == "" || !cfg.PrivateDNS {
		return tlsdns.DNSSnapshot{
			Enabled:      false,
			LighthouseIP: paths.LighthouseIP,
			Records:      map[string]string{},
		}, nil
	}
	devs, err := f.Registry.Devices()
	if err != nil {
		return tlsdns.DNSSnapshot{}, err
	}
	records := map[string]string{
		cfg.Domain:          paths.LighthouseIP,
		"ns1." + cfg.Domain: paths.LighthouseIP,
	}
	for _, d := range devs {
		if !d.Active() || d.Name == "" || d.IP == "" {
			continue
		}
		records[strings.ToLower(d.Name)+"."+cfg.Domain] = d.IP
	}
	if installedPlugins, pErr := plugins.LoadAll(f.Root); pErr == nil {
		for _, p := range installedPlugins {
			if p.Manifest.Edge == nil || p.Manifest.Edge.Subdomain == "" {
				continue
			}
			fqdn := strings.ToLower(p.Manifest.Edge.Subdomain) + "." + cfg.Domain
			if _, exists := records[fqdn]; !exists {
				records[fqdn] = paths.LighthouseIP
			}
		}
	}
	return tlsdns.DNSSnapshot{
		Domain:       cfg.Domain,
		Enabled:      true,
		LighthouseIP: paths.LighthouseIP,
		Records:      records,
	}, nil
}

// DDNSConfig loads the stored Route 53 configuration, or nil if unconfigured.
func (f *Fleet) DDNSConfig() (*ddns.Route53, error) {
	zone, ok, err := f.Registry.Setting("ddns_zone_id")
	if err != nil || !ok || zone == "" {
		return nil, err
	}
	name, _, err := f.Registry.Setting("ddns_name")
	if err != nil {
		return nil, err
	}
	prof, _, err := f.Registry.Setting("ddns_profile")
	if err != nil {
		return nil, err
	}
	nsRaw, _, err := f.Registry.Setting("ddns_nameservers")
	if err != nil {
		return nil, err
	}
	var ns []string
	if nsRaw != "" {
		ns = strings.Split(nsRaw, ",")
	}
	return &ddns.Route53{
		Name:        name,
		ZoneID:      zone,
		Profile:     prof,
		Nameservers: ns,
	}, nil
}

// SetDDNS stores Route 53 DDNS configuration in fleet.db.
func (f *Fleet) SetDDNS(cfg ddns.Route53) error {
	return f.Registry.SetSettings(map[string]string{
		"ddns_name":        cfg.Name,
		"ddns_zone_id":     cfg.ZoneID,
		"ddns_profile":     cfg.Profile,
		"ddns_nameservers": strings.Join(cfg.Nameservers, ","),
	})
}

// CAPem reads the CA certificate PEM from disk.
func (f *Fleet) CAPem() (string, error) {
	b, err := os.ReadFile(f.CACrt)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CAInfo returns the CA verification ID, fingerprint, and expiration timestamp.
func (f *Fleet) CAInfo() (CAInfo, error) {
	caPEM, err := f.CAPem()
	if err != nil {
		return CAInfo{}, err
	}
	meta, err := pki.Info(caPEM)
	if err != nil {
		return CAInfo{}, err
	}
	return CAInfo{
		CAID:        codes.ShortID(meta.Fingerprint),
		Fingerprint: meta.Fingerprint,
		NotAfter:    meta.NotAfter,
	}, nil
}

// CAID returns the short verification ID derived from the CA certificate fingerprint.
func (f *Fleet) CAID() (string, error) {
	info, err := f.CAInfo()
	if err != nil {
		return "", err
	}
	return info.CAID, nil
}

// ConfigFor renders the Nebula config YAML for dev, or returns nil for mobile devices.
func (f *Fleet) ConfigFor(dev *registry.Device) (*string, error) {
	if dev.Kind == "mobile" {
		return nil, nil
	}
	settings, err := f.Settings()
	if err != nil {
		return nil, err
	}
	blocklist, err := f.Registry.Blocklist()
	if err != nil {
		return nil, err
	}
	cfg, err := render.Render(dev.Kind, settings, blocklist, "")
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (f *Fleet) sign(pubkey, name, ip, group, passphrase string, hours int) (string, error) {
	if passphrase == "" {
		return "", newFleetErr("CA passphrase required", 400)
	}
	cert, err := pki.Sign(pki.SignOpts{
		CAKey:      f.CAKey,
		CACrt:      f.CACrt,
		Pubkey:     pubkey,
		Name:       name,
		IP:         ip,
		Group:      group,
		Passphrase: passphrase,
		Hours:      hours,
	})
	if err != nil {
		if errors.Is(err, pki.ErrInvalidPassphrase) {
			return "", newFleetErr(WrongPassphraseMsg, 401)
		}
		return "", newFleetErr("signing failed: "+err.Error(), 400)
	}
	return cert, nil
}

func (f *Fleet) mobileHours() (int, error) {
	caPEM, err := f.CAPem()
	if err != nil {
		return 0, err
	}
	meta, err := pki.Info(caPEM)
	if err != nil {
		return 0, err
	}
	rem, err := pki.HoursUntil(meta.NotAfter)
	if err != nil {
		return 0, err
	}
	return max(min(rem-1, paths.MobileCertHours), 1), nil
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
func IsAdmin(dev *registry.Device) bool {
	return dev != nil && (dev.Grp == "admin" || dev.Grp == "lighthouse")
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
	if osName != "darwin" {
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
	return res, nil
}

func normalizeApproveOpts(opts ApproveOpts) (ApproveOpts, error) {
	opts.Kind = cmp.Or(opts.Kind, "mac")
	opts.Group = cmp.Or(opts.Group, "managed")
	opts.Profile = cmp.Or(strings.ToLower(strings.TrimSpace(opts.Profile)), "personal")
	if !paths.NamePattern.MatchString(opts.Name) {
		return opts, newFleetErr("name must be lowercase letters, digits and dashes (max 32)", 400)
	}
	if opts.Kind != "mac" && opts.Kind != "mobile" {
		return opts, newFleetErr(fmt.Sprintf("unknown kind %q", opts.Kind), 400)
	}
	if !paths.ValidGroup(opts.Group) {
		return opts, newFleetErr("group must be one of "+strings.Join(paths.Groups, ", "), 400)
	}
	if !paths.ValidProfile(opts.Profile) {
		return opts, newFleetErr("profile must be one of "+strings.Join(paths.Profiles, ", "), 400)
	}
	pubkey, err := pki.NormalizePubkey(opts.Pubkey)
	if err != nil {
		return opts, newFleetErr(err.Error(), 400)
	}
	opts.Pubkey = pubkey
	return opts, nil
}

func (f *Fleet) buildApproveResult(opts ApproveOpts, dev *registry.Device, ip, cert, notAfter string) (ApproveResult, error) {
	caPEM, err := f.CAPem()
	if err != nil {
		return ApproveResult{}, err
	}
	caID, err := f.CAID()
	if err != nil {
		return ApproveResult{}, err
	}
	res := ApproveResult{
		Name: opts.Name, IP: ip, Kind: opts.Kind, Group: opts.Group, Profile: dev.Profile,
		CA: caPEM, Cert: cert, CAID: caID, NotAfter: notAfter,
	}
	if opts.Kind == "mac" {
		cfg, err := f.ConfigFor(dev)
		if err != nil {
			return ApproveResult{}, err
		}
		res.Config = cfg
		res.API = paths.MeshAPIURL()
		block, err := codes.Encode(codes.Response, map[string]any{
			"name":   res.Name,
			"ip":     res.IP,
			"kind":   res.Kind,
			"ca":     res.CA,
			"cert":   res.Cert,
			"config": res.Config,
			"api":    res.API,
			"ca_id":  res.CAID,
		})
		if err != nil {
			return ApproveResult{}, err
		}
		res.ResponseBlock = block
		return res, nil
	}
	s, err := f.Settings()
	if err != nil {
		return ApproveResult{}, err
	}
	info := &LighthouseInfo{
		IP:      paths.LighthouseIP,
		Address: fmt.Sprintf("%s:%s", s["lighthouse_host"], s["lighthouse_port"]),
	}
	if lanIP := strings.TrimSpace(s["lighthouse_lan_ip"]); lanIP != "" {
		info.LANAddress = fmt.Sprintf("%s:%s", lanIP, s["lighthouse_port"])
	}
	res.Lighthouse = info
	return res, nil
}

// Approve validates, signs, and registers (or re-keys) a device.
func (f *Fleet) Approve(opts ApproveOpts) (ApproveResult, error) {
	var err error
	opts, err = normalizeApproveOpts(opts)
	if err != nil {
		return ApproveResult{}, err
	}

	f.approveMu.Lock()
	defer f.approveMu.Unlock()

	existing, err := f.Registry.Get(opts.Name)
	if err != nil {
		return ApproveResult{}, err
	}
	if existing != nil && existing.Kind == "lighthouse" {
		return ApproveResult{}, newFleetErr("the lighthouse can't be re-approved", 409)
	}
	if existing != nil && !opts.Replace {
		return ApproveResult{}, newFleetErr(fmt.Sprintf("%s already exists (%s); pass --replace to re-key it", opts.Name, existing.IP), 409)
	}
	ip := ""
	if existing != nil {
		ip = existing.IP
	} else if ip, err = f.Registry.NextIP(); err != nil {
		return ApproveResult{}, err
	}
	hours := 0
	if opts.Kind == "mobile" {
		if hours, err = f.mobileHours(); err != nil {
			return ApproveResult{}, err
		}
	}
	cert, err := f.sign(opts.Pubkey, opts.Name, ip, opts.Group, opts.Passphrase, hours)
	if err != nil {
		return ApproveResult{}, err
	}
	meta, err := pki.Info(cert)
	if err != nil {
		return ApproveResult{}, err
	}
	if existing != nil {
		err = f.Registry.ReplaceCert(registry.ReplaceCertParams{
			Name: opts.Name, Grp: opts.Group, Pubkey: opts.Pubkey, Cert: cert,
			Fingerprint: meta.Fingerprint, NotAfter: meta.NotAfter, Reason: "replaced",
		})
	} else {
		err = f.Registry.Add(registry.AddParams{
			Name: opts.Name, IP: ip, Kind: opts.Kind, Grp: opts.Group, Profile: opts.Profile,
			Pubkey: opts.Pubkey, Cert: cert, Fingerprint: meta.Fingerprint, NotAfter: meta.NotAfter,
		})
	}
	if err != nil {
		return ApproveResult{}, err
	}
	dev, err := f.Registry.Get(opts.Name)
	if err != nil {
		return ApproveResult{}, err
	}
	if dev == nil {
		return ApproveResult{}, newFleetErr("device missing after registration", 500)
	}
	return f.buildApproveResult(opts, dev, ip, cert, meta.NotAfter)
}

// SetGroup changes a device's group by re-signing its certificate and blocklisting the old cert.
func (f *Fleet) SetGroup(name, group, passphrase string) (ApproveResult, error) {
	dev, err := f.existing(name)
	if err != nil {
		return ApproveResult{}, err
	}
	return f.Approve(ApproveOpts{
		Name:       name,
		Pubkey:     dev.Pubkey,
		Kind:       dev.Kind,
		Group:      group,
		Profile:    dev.Profile,
		Passphrase: passphrase,
		Replace:    true,
	})
}

// SetProfile updates a device's trust profile ("personal" or "work") without re-signing its Nebula cert.
func (f *Fleet) SetProfile(name, profile string) (*registry.Device, error) {
	profile = strings.ToLower(strings.TrimSpace(profile))
	if !paths.ValidProfile(profile) {
		return nil, newFleetErr("profile must be one of "+strings.Join(paths.Profiles, ", "), 400)
	}
	dev, err := f.existing(name)
	if err != nil {
		return nil, err
	}
	if dev.Kind == "lighthouse" && profile != "personal" {
		return nil, newFleetErr("the lighthouse profile must remain personal", 409)
	}
	return f.Registry.SetProfile(name, profile)
}

// SetTags updates a device's authoritative node tags on the lighthouse.
func (f *Fleet) SetTags(name string, tags []string) (*registry.Device, error) {
	if _, err := f.existing(name); err != nil {
		return nil, err
	}
	dev, err := f.Registry.SetTags(name, tags)
	if err != nil {
		return nil, newFleetErr(err.Error(), 400)
	}
	return dev, nil
}

// Revoke cuts off a device and blocklists its current certificate.
func (f *Fleet) Revoke(name string) error {
	f.approveMu.Lock()
	defer f.approveMu.Unlock()
	dev, err := f.existing(name)
	if err != nil {
		return err
	}
	if dev.Kind == "lighthouse" {
		return newFleetErr("the lighthouse can't be revoked", 409)
	}
	if !dev.Active() {
		return newFleetErr(fmt.Sprintf("%s is already revoked", name), 409)
	}
	return f.Registry.Revoke(name)
}

// List returns all devices for GET /v1/devices.
func (f *Fleet) List() ([]DeviceItem, error) {
	devs, err := f.Registry.Devices()
	if err != nil {
		return nil, err
	}
	out := make([]DeviceItem, 0, len(devs))
	for _, d := range devs {
		out = append(out, DeviceItem{
			Name:          d.Name,
			IP:            d.IP,
			Kind:          d.Kind,
			Group:         d.Grp,
			Profile:       d.Profile,
			Tags:          d.Tags,
			NotAfter:      d.NotAfter,
			LastSeen:      d.LastSeen,
			RevokedAt:     d.RevokedAt,
			ClientVersion: d.ClientVersion,
		})
	}
	return out, nil
}

// ActiveDeviceNames returns a set of all active (non-revoked) device names.
func (f *Fleet) ActiveDeviceNames() (map[string]bool, error) {
	devs, err := f.Registry.Devices()
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(devs))
	for _, d := range devs {
		if d.Active() {
			names[d.Name] = true
		}
	}
	return names, nil
}

func (f *Fleet) existing(name string) (*registry.Device, error) {
	dev, err := f.Registry.Get(name)
	if err != nil {
		return nil, err
	}
	if dev == nil {
		return nil, newFleetErr(fmt.Sprintf("no device named %s", name), 404)
	}
	return dev, nil
}

// RevokedCerts returns all revoked or replaced certificates in the PKI blocklist.
func (f *Fleet) RevokedCerts() ([]registry.RevokedCert, error) {
	return f.Registry.RevokedCerts()
}

// DeviceConfig returns the rendered Nebula config YAML for the named device.
func (f *Fleet) DeviceConfig(name string) (string, error) {
	dev, err := f.existing(name)
	if err != nil {
		return "", err
	}
	if dev.Kind == "mobile" {
		return "", newFleetErr("mobile devices do not use a server-rendered Nebula config", 400)
	}
	cfg, err := f.ConfigFor(dev)
	if err != nil {
		return "", err
	}
	if cfg == nil {
		return "", newFleetErr("config unavailable", 404)
	}
	return *cfg, nil
}

// DecodeJoinBlock parses either a FLEET JOIN REQUEST block or a Mobile Nebula X25519 public key.
func (f *Fleet) DecodeJoinBlock(raw string) (DecodedJoinBlock, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DecodedJoinBlock{}, newFleetErr("join block or public key is required", 400)
	}
	var out DecodedJoinBlock
	if strings.Contains(trimmed, "BEGIN "+codes.Request) {
		var req struct {
			Name   string `json:"name"`
			Pubkey string `json:"pubkey"`
		}
		if err := codes.Decode(codes.Request, trimmed, &req); err != nil {
			return DecodedJoinBlock{}, newFleetErr(err.Error(), 400)
		}
		pk, err := pki.NormalizePubkey(req.Pubkey)
		if err != nil {
			return DecodedJoinBlock{}, newFleetErr(err.Error(), 400)
		}
		out.Kind = "mac"
		out.Name = strings.TrimSpace(req.Name)
		out.Pubkey = pk
	} else {
		pk, err := pki.NormalizePubkey(trimmed)
		if err != nil {
			return DecodedJoinBlock{}, newFleetErr("expected a FLEET JOIN REQUEST block or NEBULA X25519 PUBLIC KEY", 400)
		}
		out.Kind = "mobile"
		out.Pubkey = pk
	}
	out.RequestID = codes.ShortID(out.Pubkey)
	if out.Name != "" {
		dev, err := f.Registry.Get(out.Name)
		if err != nil {
			return DecodedJoinBlock{}, err
		}
		if dev != nil {
			out.Existing = true
			out.ExistingIP = dev.IP
			out.ExistingGroup = dev.Grp
			out.ExistingRevoked = dev.RevokedAt != nil
		}
	}
	return out, nil
}
