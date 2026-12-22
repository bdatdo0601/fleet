package cli

import (
	"cmp"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func cmdLS(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("ls", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var data struct {
		Devices []core.DeviceItem `json:"devices"`
		CAID    string            `json:"ca_id"`
	}
	if err := client.Call(api, "GET", "/v1/devices", nil, 30*time.Second, nil, &data); err != nil {
		return err
	}
	rows := [][]string{{"NAME", "IP", "KIND", "GROUP", "PROFILE", "TAGS", "LAST SEEN", "EXPIRES", "CLIENT", "STATUS"}}
	for _, d := range data.Devices {
		status := "active"
		if d.RevokedAt != nil && *d.RevokedAt != "" {
			status = "revoked"
		}
		clientVer := "-"
		if d.ClientVersion != nil && *d.ClientVersion != "" {
			clientVer = *d.ClientVersion
		}
		exp := d.NotAfter
		if len(exp) > 10 {
			exp = exp[:10]
		}
		tagsCol := "-"
		if len(d.Tags) > 0 {
			tagsCol = strings.Join(d.Tags, ",")
		}
		rows = append(rows, []string{
			d.Name, d.IP, d.Kind, d.Group, cmp.Or(d.Profile, "personal"), tagsCol, ago(d.LastSeen), exp, clientVer, status,
		})
	}
	printTable(cio.Stdout, rows)
	cio.printf("\nCA id %s\n", data.CAID)
	return nil
}

func cmdRevoke(args []string, cio *IO) error {
	fs := flag.NewFlagSet("revoke", flag.ContinueOnError)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet revoke NAME")
	}
	name := pos[0]
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if err := cio.confirm(fmt.Sprintf("Revoke %s? It loses access everywhere within ~5 minutes.", name)); err != nil {
		return err
	}
	if err := client.Call(api, "POST", "/v1/revoke", map[string]string{"name": name}, 30*time.Second, nil, nil); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("revoked %s. Also remove its SSH key from authorized_keys on machines it could reach.", name))
	return nil
}

func cmdSet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	group := fs.String("group", "", "new group ("+strings.Join(paths.Groups, "|")+")")
	showQR := fs.Bool("qr", false, "render scannable terminal QR codes for mobile certificate and CA")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || !paths.ValidGroup(*group) {
		return fmt.Errorf("usage: fleet set NAME --group %s [--qr]", strings.Join(paths.Groups, "|"))
	}
	name := pos[0]
	var resp core.ApproveResult
	if err := withPassphrase(cio, "/v1/set-group", map[string]any{
		"name":  name,
		"group": *group,
	}, &resp); err != nil {
		return err
	}
	if resp.Kind == "mobile" {
		printMobile(cio, resp, *showQR)
		cio.info("replace the certificate in the app; the old one is now revoked")
	} else {
		cio.info(fmt.Sprintf("%s is now %s; it picks up its new certificate on its next sync (<= 5 min)", name, *group))
	}
	return nil
}

func cmdSetProfile(args []string, cio *IO) error {
	fs := flag.NewFlagSet("set-profile", flag.ContinueOnError)
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 || !paths.ValidProfile(strings.ToLower(pos[1])) {
		return fmt.Errorf("usage: fleet set-profile NAME personal|work")
	}
	name := pos[0]
	profile := strings.ToLower(pos[1])
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Name    string `json:"name"`
		Profile string `json:"profile"`
	}
	if err := client.Call(api, "POST", "/v1/set-profile", map[string]string{
		"name":    name,
		"profile": profile,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("%s trust profile set to %s", resp.Name, resp.Profile))
	return nil
}

func splitTagList(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if t := strings.ToLower(strings.TrimSpace(part)); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func cmdSetTags(args []string, cio *IO) error {
	fs := flag.NewFlagSet("set-tags", flag.ContinueOnError)
	setRaw := fs.String("set", "", "comma-separated replacement tags")
	addRaw := fs.String("add", "", "comma-separated tags to add")
	rmRaw := fs.String("rm", "", "comma-separated tags to remove")
	clearAll := fs.Bool("clear", false, "clear all tags on the device")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (!*clearAll && *setRaw == "" && *addRaw == "" && *rmRaw == "") {
		return fmt.Errorf("usage: fleet set-tags NAME (--set a,b | --add a,b | --rm a,b | --clear)")
	}
	if *clearAll && (*setRaw != "" || *addRaw != "" || *rmRaw != "") {
		return fmt.Errorf("--clear cannot be combined with --set, --add, or --rm")
	}
	name := strings.TrimSpace(pos[0])
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var nextTags []string
	switch {
	case *clearAll:
		nextTags = []string{}
	case *setRaw != "":
		nextTags = splitTagList(*setRaw)
	default:
		nextTags, err = updateExistingDeviceTags(api, name, *addRaw, *rmRaw)
		if err != nil {
			return err
		}
	}
	var resp struct {
		OK   bool     `json:"ok"`
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	if err := client.Call(api, "POST", "/v1/set-tags", map[string]any{
		"name": name,
		"tags": nextTags,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if len(resp.Tags) == 0 {
		cio.info(fmt.Sprintf("%s tags cleared", resp.Name))
	} else {
		cio.info(fmt.Sprintf("%s tags set to %s", resp.Name, strings.Join(resp.Tags, ", ")))
	}
	return nil
}

func updateExistingDeviceTags(api, name, addRaw, rmRaw string) ([]string, error) {
	var listResp struct {
		Devices []struct {
			Name string   `json:"name"`
			Tags []string `json:"tags"`
		} `json:"devices"`
	}
	if err := client.Call(api, "GET", "/v1/devices", nil, 15*time.Second, nil, &listResp); err != nil {
		return nil, err
	}
	var nextTags []string
	found := false
	for _, d := range listResp.Devices {
		if d.Name == name {
			nextTags = append(nextTags, d.Tags...)
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("no device named %s", name)
	}
	for _, t := range splitTagList(addRaw) {
		if !slices.Contains(nextTags, t) {
			nextTags = append(nextTags, t)
		}
	}
	rmSet := make(map[string]bool)
	for _, t := range splitTagList(rmRaw) {
		rmSet[t] = true
	}
	return slices.DeleteFunc(nextTags, func(t string) bool { return rmSet[t] }), nil
}
