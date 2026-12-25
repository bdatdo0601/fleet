package core

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/qr"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func normalizeApproveOpts(opts ApproveOpts) (ApproveOpts, error) {
	opts.Kind = cmp.Or(opts.Kind, "mac")
	opts.Group = cmp.Or(opts.Group, "managed")
	opts.Profile = cmp.Or(strings.ToLower(strings.TrimSpace(opts.Profile)), "personal")
	if !paths.NamePattern.MatchString(opts.Name) {
		return opts, newFleetErr("name must be lowercase letters, digits and dashes (max 32)", 400)
	}
	if paths.ReserveRexPrefix(opts.Name) {
		return opts, newFleetErr("device names cannot start with reserved prefix 'rex-'", 400)
	}
	if paths.ReserveVNCPrefix(opts.Name) {
		return opts, newFleetErr("device names cannot start with reserved prefix 'vnc-'", 400)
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
		dnsDomain := ""
		if f.TLSEnforced() {
			if tlsCfg, tErr := f.TLSConfig(); tErr == nil && tlsCfg != nil && strings.TrimSpace(tlsCfg.Domain) != "" {
				dnsDomain = strings.TrimSpace(tlsCfg.Domain)
				res.API = "https://" + dnsDomain
			}
		}
		payload := map[string]any{
			"name":   res.Name,
			"ip":     res.IP,
			"kind":   res.Kind,
			"ca":     res.CA,
			"cert":   res.Cert,
			"config": res.Config,
			"api":    res.API,
			"ca_id":  res.CAID,
		}
		if dnsDomain != "" {
			payload["dns_domain"] = dnsDomain
		}
		if priv, pub, kErr := auth.LoadIdentityKey(f.Root); kErr == nil {
			cfgStr := ""
			if res.Config != nil {
				cfgStr = *res.Config
			}
			cfgHash := auth.ConfigSHA256(cfgStr)
			payload["hub_pub"] = auth.EncodePublicKeyBase64(pub)
			payload["config_sha256"] = cfgHash
			if sig, sErr := auth.SignJoinEnvelope(priv, auth.JoinEnvelope{
				Name:         res.Name,
				IP:           res.IP,
				API:          res.API,
				DNSDomain:    dnsDomain,
				CAID:         res.CAID,
				ConfigSHA256: cfgHash,
			}); sErr == nil {
				payload["sig"] = sig
			}
		}
		block, err := codes.Encode(codes.Response, payload)
		if err != nil {
			return ApproveResult{}, err
		}
		res.ResponseBlock = block
		return res, nil
	}
	info, err := f.lighthouseInfo()
	if err != nil {
		return ApproveResult{}, err
	}
	res.Lighthouse = info
	if opts.Kind == "mobile" {
		if certQR, qrErr := qr.RenderPNGDataURI(strings.TrimSpace(cert), 256); qrErr == nil {
			res.CertQRDataURI = certQR
		}
		if caQR, qrErr := qr.RenderPNGDataURI(strings.TrimSpace(caPEM), 256); qrErr == nil {
			res.CAQRDataURI = caQR
		}
	}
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
	switch opts.Kind {
	case "mobile":
		if hours, err = f.mobileHours(); err != nil {
			return ApproveResult{}, err
		}
	case "mac":
		if hours, err = f.macHours(); err != nil {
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
	f.NotifyEdgeStateChanged()
	return f.buildApproveResult(opts, dev, ip, cert, meta.NotAfter)
}

// SetGroup changes a device's group by re-signing its certificate and blocklisting the old cert.
func (f *Fleet) SetGroup(name, group, passphrase string) (ApproveResult, error) {
	dev, err := f.existing(name)
	if err != nil {
		return ApproveResult{}, err
	}
	res, err := f.Approve(ApproveOpts{
		Name:       name,
		Pubkey:     dev.Pubkey,
		Kind:       dev.Kind,
		Group:      group,
		Profile:    dev.Profile,
		Passphrase: passphrase,
		Replace:    true,
	})
	return f.finishSetGroup(name, res, err)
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
	dev, err = f.Registry.SetProfile(name, profile)
	if err == nil {
		f.NotifyEdgeStateChanged()
	}
	return dev, err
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
	f.NotifyEdgeStateChanged()
	return dev, nil
}

// Revoke cuts off a device, blocklists its cert, cancels watches, and pushes mesh/edge invalidation.
func (f *Fleet) Revoke(name string) error {
	return f.revokeDevice(name)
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
			NebulaVersion: d.NebulaVersion,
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

// RenewCertOpts configures Fleet.RenewCert for deadlock-free routine certificate rotation.
type RenewCertOpts struct {
	Name       string `json:"name"`
	Group      string `json:"group,omitempty"`
	Hours      int    `json:"hours,omitempty"`
	Passphrase string `json:"passphrase"`
}

// RenewCert signs a fresh certificate for an active device using its existing public key
// without immediately blocklisting the old certificate, allowing sleeping Macs to pull and reload cleanly.
func (f *Fleet) RenewCert(opts RenewCertOpts) (ApproveResult, error) {
	f.approveMu.Lock()
	defer f.approveMu.Unlock()

	dev, err := f.existing(strings.TrimSpace(opts.Name))
	if err != nil {
		return ApproveResult{}, err
	}
	if !dev.Active() {
		return ApproveResult{}, newFleetErr(fmt.Sprintf("%s is revoked; use approve --replace", dev.Name), 409)
	}
	grp := cmp.Or(strings.TrimSpace(opts.Group), dev.Grp)
	if dev.Kind != "lighthouse" && !paths.ValidGroup(grp) {
		return ApproveResult{}, newFleetErr("group must be one of "+strings.Join(paths.Groups, ", "), 400)
	}
	hours := opts.Hours
	if hours <= 0 {
		switch dev.Kind {
		case "mobile":
			hours, err = f.mobileHours()
		case "mac":
			hours, err = f.macHours()
		}
		if err != nil {
			return ApproveResult{}, err
		}
	}
	cert, err := f.sign(dev.Pubkey, dev.Name, dev.IP, grp, opts.Passphrase, hours)
	if err != nil {
		return ApproveResult{}, err
	}
	meta, err := pki.Info(cert)
	if err != nil {
		return ApproveResult{}, err
	}
	if err := f.Registry.RenewCert(registry.ReplaceCertParams{
		Name:        dev.Name,
		Grp:         grp,
		Pubkey:      dev.Pubkey,
		Cert:        cert,
		Fingerprint: meta.Fingerprint,
		NotAfter:    meta.NotAfter,
		Reason:      "renewed",
	}); err != nil {
		return ApproveResult{}, err
	}
	updated, err := f.Registry.Get(dev.Name)
	if err != nil || updated == nil {
		return ApproveResult{}, newFleetErr("device missing after cert renewal", 500)
	}
	f.NotifyEdgeStateChanged()
	if f.OnSyncNeeded != nil {
		f.OnSyncNeeded(SyncPushEvent{Scope: SyncScopeFull, Reason: "cert-renewed", TargetDevice: dev.Name})
	}
	return f.buildApproveResult(ApproveOpts{
		Name:    updated.Name,
		Pubkey:  updated.Pubkey,
		Kind:    updated.Kind,
		Group:   updated.Grp,
		Profile: updated.Profile,
	}, updated, updated.IP, cert, meta.NotAfter)
}

// ExpiringCerts returns active devices whose certificates expire within withinDays days.
func (f *Fleet) ExpiringCerts(withinDays int) ([]DeviceItem, error) {
	if withinDays <= 0 {
		withinDays = 14
	}
	devs, err := f.Registry.Devices()
	if err != nil {
		return nil, err
	}
	var out []DeviceItem
	for _, d := range devs {
		if !d.Active() || strings.TrimSpace(d.NotAfter) == "" {
			continue
		}
		hours, hErr := pki.HoursUntil(d.NotAfter)
		if hErr != nil {
			continue
		}
		if hours <= withinDays*24 {
			out = append(out, DeviceItem{
				Name:          d.Name,
				IP:            d.IP,
				Kind:          d.Kind,
				Group:         d.Grp,
				Profile:       d.Profile,
				Tags:          d.Tags,
				NotAfter:      d.NotAfter,
				LastSeen:      d.LastSeen,
				ClientVersion: d.ClientVersion,
				NebulaVersion: d.NebulaVersion,
			})
		}
	}
	return out, nil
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
