package core

import (
	"errors"
	"os"

	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/render"
)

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
	cfg, err := render.RenderForDevice(dev.Kind, dev.Grp, settings, blocklist, "")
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

func (f *Fleet) macHours() (int, error) {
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
	return max(min(rem-1, paths.MacCertHours), 1), nil
}
