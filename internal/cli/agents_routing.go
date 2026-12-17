package cli

import (
	"cmp"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/session"
)

func cmdAgentsPathsList(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths", flag.ContinueOnError)
	device := fs.String("device", "", "filter by fleet device name")
	query := fs.String("q", "", "filter by path, repo, or device substring")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents paths [--device D] [--q TEXT] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *device != "" {
		q.Set("device", *device)
	}
	if *query != "" {
		q.Set("q", *query)
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var resp struct {
		Paths      []agents.TrackedPath `json:"paths"`
		Repos      []string             `json:"repos"`
		Workspaces map[string][]string  `json:"workspaces"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/paths"+qs, nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	if len(resp.Paths) == 0 {
		cio.printf("no tracked directories or repos yet\n")
		return nil
	}
	rows := [][]string{{"DEVICE", "REPO", "SUBPATH", "PATH", "USES", "SOURCE", "LAST SEEN"}}
	for _, p := range resp.Paths {
		ls := p.LastSeen
		rows = append(rows, []string{
			p.Device, cmp.Or(p.Repo, "-"), cmp.Or(p.Subpath, "-"), p.Path,
			fmt.Sprintf("%d", p.UseCount), cmp.Or(p.Source, "-"), ago(&ls),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdAgentsPathsAdd(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths add", flag.ContinueOnError)
	device := fs.String("device", "", "target fleet device (defaults to local device)")
	repo := fs.String("repo", "", "optional repository name")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents paths add PATH [--device D] [--repo R] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res map[string]any
	if err := client.Call(api, http.MethodPost, "/v1/agents/paths", map[string]string{
		"device": strings.TrimSpace(*device),
		"path":   pos[0],
		"repo":   strings.TrimSpace(*repo),
	}, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	repoStr, _ := res["repo"].(string)
	cio.printf("tracked %s:%s (repo=%s)\n", res["device"], res["path"], cmp.Or(repoStr, "-"))
	return nil
}

func cmdAgentsPathsRemove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths rm", flag.ContinueOnError)
	device := fs.String("device", "", "target fleet device (defaults to local device)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents paths rm PATH [--device D] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{"path": {pos[0]}}
	if *device != "" {
		q.Set("device", strings.TrimSpace(*device))
	}
	var res struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	if err := client.Call(api, http.MethodDelete, "/v1/agents/paths?"+q.Encode(), nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("removed=%v\n", res.Deleted)
	return nil
}

func cmdAgentsPaths(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "add":
			return cmdAgentsPathsAdd(args[1:], cio)
		case "rm", "remove", "delete":
			return cmdAgentsPathsRemove(args[1:], cio)
		case "ls":
			return cmdAgentsPathsList(args[1:], cio)
		}
	}
	return cmdAgentsPathsList(args, cio)
}

func printRoutingConfig(cfg agents.RoutingConfig, cio *IO) {
	cio.printf("strategy=%s policy=%s devices=%s\n",
		cmp.Or(cfg.DefaultStrategy, agents.StrategyLeastAgents),
		cmp.Or(cfg.DefaultPolicy, string(session.PolicyAuto)),
		cmp.Or(strings.Join(cfg.DefaultDevices, ","), "-"),
	)
	cio.printf("%-16s %d\n", "workspaces:", len(cfg.Devices))
	devs := make([]string, 0, len(cfg.Devices))
	for d := range cfg.Devices {
		devs = append(devs, d)
	}
	sort.Strings(devs)
	for _, d := range devs {
		cio.printf("  %s -> %s\n", d, cfg.Devices[d].WorkspaceDir)
	}
}

func cmdAgentsRoutingWorkspace(api string, sub []string, cio *IO) error {
	var cur struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/config", nil, 15*time.Second, nil, &cur); err != nil {
		return err
	}
	devs := map[string]agents.DeviceWorkspace{}
	maps.Copy(devs, cur.Config.Devices)
	switch {
	case len(sub) == 2 && sub[0] == "rm":
		delete(devs, sub[1])
	case len(sub) == 2:
		devs[sub[0]] = agents.DeviceWorkspace{WorkspaceDir: sub[1]}
	default:
		return fmt.Errorf("usage: fleet agents routing workspace DEVICE DIR | workspace rm DEVICE")
	}
	var resp struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/config", agents.RoutingConfigUpdate{
		Devices: devs,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	printRoutingConfig(resp.Config, cio)
	return nil
}

func cmdAgentsRoutingDefault(api string, args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents routing default", flag.ContinueOnError)
	devicesFlag := fs.String("devices", "", "comma-separated default devices")
	strategyFlag := fs.String("strategy", "", "routing strategy (least_agents|round_robin)")
	policyFlag := fs.String("policy", "", "default permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents routing default [--devices D1,D2] [--strategy S] [--policy P]")
	}
	upd := agents.RoutingConfigUpdate{}
	if *devicesFlag != "" {
		var list []string
		for d := range strings.SplitSeq(*devicesFlag, ",") {
			if trim := strings.TrimSpace(d); trim != "" {
				list = append(list, trim)
			}
		}
		upd.DefaultDevices = &list
	}
	if *strategyFlag != "" {
		upd.DefaultStrategy = strategyFlag
	}
	if *policyFlag != "" {
		upd.DefaultPolicy = policyFlag
	}
	var resp struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/config", upd, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	printRoutingConfig(resp.Config, cio)
	return nil
}

func cmdAgentsRouting(args []string, cio *IO) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "ls" || args[0] == "show" {
		var resp struct {
			Config agents.RoutingConfig `json:"config"`
		}
		if err := client.Call(api, http.MethodGet, "/v1/agents/config", nil, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		printRoutingConfig(resp.Config, cio)
		return nil
	}
	switch args[0] {
	case "workspace":
		return cmdAgentsRoutingWorkspace(api, args[1:], cio)
	case "default":
		return cmdAgentsRoutingDefault(api, args[1:], cio)
	default:
		return fmt.Errorf("usage: fleet agents routing ls | workspace DEVICE DIR | workspace rm DEVICE | default [--devices D1,D2]")
	}
}
