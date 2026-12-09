package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func pluginUsageText() string {
	return `usage: fleet plugin <subcommand> [options]

Subcommands:
  install [--state-dir DIR] <manifest-or-dir>   validate and install a plugin manifest and skills
  list    [--state-dir DIR] [--json]            list installed Fleet plugins
  doctor  [--state-dir DIR] [name]              verify installed plugin manifests and upstream health
  remove  [--state-dir DIR] <name>              remove an installed Fleet plugin
`
}

func resolvePluginStateDir(raw string) string {
	return cmp.Or(strings.TrimSpace(raw), paths.StateDir())
}

func cmdPlugin(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", pluginUsageText())
		return nil
	}
	handlers := map[string]func([]string, *IO) error{
		"install": cmdPluginInstall,
		"list":    cmdPluginList,
		"doctor":  cmdPluginDoctor,
		"remove":  cmdPluginRemove,
	}
	sub, rest := args[0], args[1:]
	fn, ok := handlers[sub]
	if !ok {
		return fmt.Errorf("unknown plugin subcommand %q\n\n%s", sub, pluginUsageText())
	}
	return fn(rest, cio)
}

func cmdPluginInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin install [--state-dir DIR] <manifest-or-dir>")
	}
	inst, err := plugins.Install(resolvePluginStateDir(*stateDir), pos[0])
	if err != nil {
		return err
	}
	cio.info(fmt.Sprintf("installed plugin %s@%s -> %s", inst.Manifest.Name, inst.Manifest.Version, inst.Dir))
	if inst.Manifest.Edge != nil && inst.Manifest.Edge.Subdomain != "" {
		cio.printf("  edge subdomain: %s (exposure=%s)\n", inst.Manifest.Edge.Subdomain, inst.Manifest.Edge.Exposure)
	}
	if inst.Manifest.Service != nil {
		cio.printf("  upstream:       %s (health=%s)\n", inst.Manifest.Service.Upstream, inst.Manifest.Service.Health)
	}
	if inst.Manifest.MCP != nil {
		cio.printf("  mcp endpoint:   %s (%s)\n", inst.Manifest.MCP.URL, inst.Manifest.MCP.Transport)
	}
	cio.printf("  skills bundled: %d\n", len(inst.SkillDirs))
	return nil
}

func cmdPluginList(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin list", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	list, err := plugins.LoadAll(resolvePluginStateDir(*stateDir))
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, list)
	}
	if len(list) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	tw := tabwriter.NewWriter(cio.Stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tVERSION\tSUBDOMAIN\tUPSTREAM\tMCP\tSKILLS")
	for _, p := range list {
		sub, up, mcpURL := "-", "-", "-"
		if p.Manifest.Edge != nil && p.Manifest.Edge.Subdomain != "" {
			sub = p.Manifest.Edge.Subdomain
		}
		if p.Manifest.Service != nil && p.Manifest.Service.Upstream != "" {
			up = p.Manifest.Service.Upstream
		}
		if p.Manifest.MCP != nil && p.Manifest.MCP.URL != "" {
			mcpURL = p.Manifest.MCP.URL
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n",
			p.Manifest.Name, p.Manifest.Version, sub, up, mcpURL, len(p.SkillDirs))
	}
	return tw.Flush()
}

func cmdPluginDoctor(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin doctor", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin doctor [--state-dir DIR] [name]")
	}
	list, err := plugins.LoadAll(resolvePluginStateDir(*stateDir))
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		target := strings.ToLower(strings.TrimSpace(pos[0]))
		var filtered []plugins.InstalledPlugin
		for _, p := range list {
			if p.Manifest.Name == target {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return fmt.Errorf("plugin %q is not installed", target)
		}
		list = filtered
	}
	if len(list) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	unhealthy := 0
	for _, p := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st := plugins.CheckHealth(ctx, p, nil)
		cancel()
		if st.Healthy {
			cio.printf("OK   %s (%s)\n", st.Name, cmp.Or(st.HealthURL, "no service endpoint"))
		} else {
			unhealthy++
			cio.printf("FAIL %s (%s): %s\n", st.Name, st.HealthURL, st.Error)
		}
	}
	if unhealthy > 0 {
		return fmt.Errorf("%d plugin health check(s) failed", unhealthy)
	}
	return nil
}

func cmdPluginRemove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin remove", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin remove [--state-dir DIR] <name>")
	}
	name := strings.ToLower(strings.TrimSpace(pos[0]))
	if err := plugins.Remove(resolvePluginStateDir(*stateDir), name); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("removed plugin %s", name))
	return nil
}
