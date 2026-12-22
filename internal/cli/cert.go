package cli

import (
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
)

func cmdCert(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet cert renew|expiring [options]")
	}
	switch args[0] {
	case "renew":
		return cmdCertRenew(args[1:], cio)
	case "expiring":
		return cmdCertExpiring(args[1:], cio)
	default:
		return fmt.Errorf("unknown cert subcommand %q (expected renew|expiring)", args[0])
	}
}

func cmdCertRenew(args []string, cio *IO) error {
	fs := flag.NewFlagSet("cert renew", flag.ContinueOnError)
	group := fs.String("group", "", "optional group override")
	hours := fs.Int("hours", 0, "optional certificate lifetime in hours")
	showQR := fs.Bool("qr", false, "render scannable terminal QR codes for mobile certificate and CA")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet cert renew <device> [--group G] [--hours N] [--qr]")
	}
	devName := strings.TrimSpace(pos[0])
	if grp := strings.TrimSpace(*group); grp != "" && !paths.ValidGroup(grp) {
		return fmt.Errorf("--group must be one of %s", strings.Join(paths.Groups, ", "))
	}
	if *hours < 0 {
		return fmt.Errorf("--hours must be non-negative")
	}
	payload := map[string]any{"name": devName}
	if grp := strings.TrimSpace(*group); grp != "" {
		payload["group"] = grp
	}
	if *hours > 0 {
		payload["hours"] = *hours
	}
	var resp core.ApproveResult
	if err := withPassphrase(cio, "/v1/cert/renew", payload, &resp); err != nil {
		return err
	}
	if resp.Kind == "mobile" {
		printMobile(cio, resp, *showQR)
		cio.info("scan or paste the new certificate in Mobile Nebula; the previous certificate remains valid until expiry")
		return nil
	}
	cio.printf("renewed %s (%s, group=%s, expires=%s)\n", resp.Name, resp.IP, resp.Group, resp.NotAfter)
	return nil
}

func cmdCertExpiring(args []string, cio *IO) error {
	fs := flag.NewFlagSet("cert expiring", flag.ContinueOnError)
	days := fs.Int("days", 14, "list certificates expiring within this many days")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if *days <= 0 {
		return fmt.Errorf("--days must be positive")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var list struct {
		Devices []core.DeviceItem `json:"devices"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/devices", nil, 15*time.Second, nil, &list); err != nil {
		return err
	}
	maxHours := *days * 24
	var expiring []struct {
		dev   core.DeviceItem
		hours int
	}
	for _, d := range list.Devices {
		if d.RevokedAt != nil && strings.TrimSpace(*d.RevokedAt) != "" {
			continue
		}
		if strings.TrimSpace(d.NotAfter) == "" {
			continue
		}
		hrs, hErr := pki.HoursUntil(d.NotAfter)
		if hErr != nil {
			continue
		}
		if hrs <= maxHours {
			expiring = append(expiring, struct {
				dev   core.DeviceItem
				hours int
			}{dev: d, hours: hrs})
		}
	}
	if len(expiring) == 0 {
		cio.printf("No certificates expiring within %d days.\n", *days)
		return nil
	}
	cio.printf("%-20s %-14s %-14s %-10s %s\n", "DEVICE", "IP", "GROUP", "REMAINING", "EXPIRES")
	for _, item := range expiring {
		rem := fmt.Sprintf("%dh", item.hours)
		if item.hours < 0 {
			rem = "EXPIRED"
		} else if item.hours >= 48 {
			rem = fmt.Sprintf("%dd", item.hours/24)
		}
		cio.printf("%-20s %-14s %-14s %-10s %s\n", item.dev.Name, item.dev.IP, item.dev.Group, rem, item.dev.NotAfter)
	}
	return nil
}
