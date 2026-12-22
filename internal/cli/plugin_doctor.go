package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/server"
)

func fetchRemotePluginDoctor(target string) ([]server.PluginDoctorEntry, error) {
	api, err := client.ResolveAPI("")
	if err != nil {
		return nil, err
	}
	path := "/v1/plugins/doctor"
	if target != "" {
		path += "?name=" + url.QueryEscape(target)
	}
	var resp struct {
		Healthy bool                       `json:"healthy"`
		Plugins []server.PluginDoctorEntry `json:"plugins"`
	}
	if err := client.Call(api, http.MethodGet, path, nil, 30*time.Second, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Plugins, nil
}

func runLocalPluginDoctor(stateDir, target string) ([]server.PluginDoctorEntry, error) {
	list, err := plugins.LoadAll(resolvePluginStateDir(stateDir))
	if err != nil {
		return nil, err
	}
	if target != "" {
		clean := strings.ToLower(target)
		var filtered []plugins.InstalledPlugin
		for _, p := range list {
			if p.Manifest.Name == clean {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("plugin %q is not installed", clean)
		}
		list = filtered
	}
	entries := make([]server.PluginDoctorEntry, 0, len(list))
	shellPath := plugins.CachedLoginShellPath()
	for _, p := range list {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		st := plugins.CheckHealth(ctx, p, nil)
		prereqs := plugins.CheckPrerequisites(ctx, p, plugins.PrereqCheckOpts{Passive: true, ShellPath: shellPath})
		cancel()
		relSt, _ := plugins.LoadReleaseState(p.Dir)
		healthy := st.Healthy
		errMsg := st.Error
		for _, pr := range prereqs {
			if pr.Status == plugins.PrereqStatusMissing && !pr.Optional {
				healthy = false
				if errMsg == "" {
					errMsg = fmt.Sprintf("missing prerequisite %s: %s", pr.ID, pr.Detail)
				}
			}
		}
		entries = append(entries, server.PluginDoctorEntry{
			Name:          st.Name,
			Subdomain:     st.Subdomain,
			HealthURL:     st.HealthURL,
			StatusCode:    st.StatusCode,
			Healthy:       healthy,
			Error:         errMsg,
			ReleaseTag:    relSt.Tag,
			Prerequisites: prereqs,
		})
	}
	return entries, nil
}

func printPluginDoctorEntries(cio *IO, entries []server.PluginDoctorEntry, jsonOut bool) error {
	if jsonOut {
		if entries == nil {
			entries = []server.PluginDoctorEntry{}
		}
		if err := writeJSONOut(cio.Stdout, entries); err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Healthy {
				return errors.New("plugin health check(s) failed")
			}
		}
		return nil
	}
	if len(entries) == 0 {
		cio.printf("no plugins installed\n")
		return nil
	}
	unhealthy := 0
	for _, st := range entries {
		tagNote := ""
		if st.ReleaseTag != "" {
			tagNote = ", release=" + st.ReleaseTag
		}
		if st.Healthy {
			cio.printf("OK   %s (%s%s)\n", st.Name, cmp.Or(st.HealthURL, "no service endpoint"), tagNote)
		} else {
			unhealthy++
			cio.printf("FAIL %s (%s%s): %s\n", st.Name, st.HealthURL, tagNote, st.Error)
		}
		for _, pr := range st.Prerequisites {
			if pr.Status == plugins.PrereqStatusMissing {
				level := "WARN"
				if !pr.Optional {
					level = "FAIL"
				}
				cio.printf("  %s prereq [%s]: %s\n", level, pr.ID, pr.Detail)
			}
		}
	}
	if unhealthy > 0 {
		return fmt.Errorf("%d plugin health check(s) failed", unhealthy)
	}
	return nil
}

func cmdPluginDoctor(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin doctor", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("usage: fleet plugin doctor [--state-dir DIR] [--json] [name]")
	}
	target := ""
	if len(pos) == 1 {
		target = strings.TrimSpace(pos[0])
	}
	var entries []server.PluginDoctorEntry
	if strings.TrimSpace(*stateDir) == "" {
		entries, err = fetchRemotePluginDoctor(target)
	} else {
		entries, err = runLocalPluginDoctor(*stateDir, target)
	}
	if err != nil {
		return err
	}
	return printPluginDoctorEntries(cio, entries, *jsonOut)
}
