package core

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/render"
)

// MobileTemplateResult is returned by GET /v1/mobile-template.
type MobileTemplateResult struct {
	CA         string          `json:"ca"`
	CAID       string          `json:"ca_id"`
	Group      string          `json:"group"`
	Lighthouse *LighthouseInfo `json:"lighthouse"`
	Config     string          `json:"config"`
}

func (f *Fleet) lighthouseInfo() (*LighthouseInfo, error) {
	s, err := f.Settings()
	if err != nil {
		return nil, err
	}
	info := &LighthouseInfo{
		IP:      paths.LighthouseIP,
		Address: fmt.Sprintf("%s:%s", s["lighthouse_host"], s["lighthouse_port"]),
	}
	if lanIP := strings.TrimSpace(s["lighthouse_lan_ip"]); lanIP != "" {
		info.LANAddress = fmt.Sprintf("%s:%s", lanIP, s["lighthouse_port"])
	}
	if tlsCfg, tErr := f.TLSConfig(); tErr == nil && tlsCfg != nil && tlsCfg.Domain != "" && tlsCfg.PrivateDNS {
		info.DNSDomain = tlsCfg.Domain
	}
	if blocklist, bErr := f.Registry.Blocklist(); bErr == nil && len(blocklist) > 0 {
		info.Blocklist = blocklist
	}
	return info, nil
}

// MobileTemplate builds a keyless Mobile Nebula YAML configuration template for keep-key-on-phone import.
func (f *Fleet) MobileTemplate(group string) (MobileTemplateResult, error) {
	group = cmp.Or(strings.ToLower(strings.TrimSpace(group)), "admin")
	if !paths.ValidGroup(group) {
		return MobileTemplateResult{}, newFleetErr("group must be one of "+strings.Join(paths.Groups, ", "), 400)
	}
	caPEM, err := f.CAPem()
	if err != nil {
		return MobileTemplateResult{}, err
	}
	caID, err := f.CAID()
	if err != nil {
		return MobileTemplateResult{}, err
	}
	lh, err := f.lighthouseInfo()
	if err != nil {
		return MobileTemplateResult{}, err
	}
	cfg, err := render.RenderMobileConfig(render.MobileConfigInput{
		Group: group,
		CA:    caPEM,
		Lighthouse: render.MobileLighthouse{
			IP:         lh.IP,
			Address:    lh.Address,
			LANAddress: lh.LANAddress,
			DNSDomain:  lh.DNSDomain,
		},
		Blocklist:      lh.Blocklist,
		APIPort:        paths.APIPort(),
		TLSEnforced:    f.TLSEnforced(),
		SSHVNCDisabled: f.SSHVNCDisabled(),
	})
	if err != nil {
		return MobileTemplateResult{}, err
	}
	return MobileTemplateResult{
		CA:         caPEM,
		CAID:       caID,
		Group:      group,
		Lighthouse: lh,
		Config:     cfg,
	}, nil
}
