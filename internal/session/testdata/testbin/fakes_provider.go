package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

func runFakeProvBrew(args []string) int {
	if len(args) < 3 {
		return 2
	}
	cfgPath, logPath, prefix := args[0], args[1], args[2]
	cliArgs := args[3:]
	var cfg struct {
		Casks     []string `json:"casks"`
		Formulae  []string `json:"formulae"`
		FailCmd   string   `json:"fail_cmd"`
		FailItems []string `json:"fail_items"`
		Outdated  struct {
			Formulae []map[string]any `json:"formulae"`
			Casks    []map[string]any `json:"casks"`
		} `json:"outdated"`
	}
	readJSONFile(cfgPath, &cfg)
	var logEntries []map[string]any
	readJSONFile(logPath, &logEntries)
	logEntries = append(logEntries, map[string]any{"args": cliArgs, "no_auto_update": os.Getenv("HOMEBREW_NO_AUTO_UPDATE")})
	writeJSONFile(logPath, logEntries)
	return handleFakeProvBrewCmd(cliArgs, prefix, cfg.Casks, cfg.Formulae, cfg.FailCmd, cfg.FailItems, cfg.Outdated.Formulae, cfg.Outdated.Casks)
}

func handleFakeProvBrewCmd(cliArgs []string, prefix string, casks, formulae []string, failCmd string, failItems []string, outdatedF, outdatedC []map[string]any) int {
	switch {
	case slices.Equal(cliArgs, []string{"--prefix"}):
		fmt.Println(prefix)
		return 0
	case slices.Equal(cliArgs, []string{"list", "--cask"}):
		for _, c := range casks {
			fmt.Println(c)
		}
		return 0
	case slices.Equal(cliArgs, []string{"list", "--formula"}):
		for _, f := range formulae {
			fmt.Println(f)
		}
		return 0
	case slices.Equal(cliArgs, []string{"update"}):
		if failCmd == "update" {
			fmt.Fprintln(os.Stderr, "brew update failed")
			return 1
		}
		return 0
	case len(cliArgs) >= 3 && cliArgs[0] == "outdated" && cliArgs[1] == "--json=v2" && cliArgs[2] == "--greedy":
		if failCmd == "outdated" {
			fmt.Fprintln(os.Stderr, "brew outdated failed")
			return 1
		}
		return printFilteredOutdated(cliArgs[3:], outdatedF, outdatedC)
	case len(cliArgs) > 0 && cliArgs[0] == "upgrade":
		target := cliArgs[len(cliArgs)-1]
		if slices.Contains(failItems, target) {
			fmt.Fprintf(os.Stderr, "upgrade failed for %s\n", target)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unexpected brew args: %v\n", cliArgs)
		return 1
	}
}

func printFilteredOutdated(wanted []string, formulae, casks []map[string]any) int {
	outF := make([]map[string]any, 0)
	for _, f := range formulae {
		if name, _ := f["name"].(string); slices.Contains(wanted, name) {
			outF = append(outF, f)
		}
	}
	outC := make([]map[string]any, 0)
	for _, c := range casks {
		if name, _ := c["name"].(string); slices.Contains(wanted, name) {
			outC = append(outC, c)
		}
	}
	b, _ := json.Marshal(map[string]any{"formulae": outF, "casks": outC})
	fmt.Println(string(b))
	return 0
}

func runFakeProvRex(args []string) int {
	if len(args) < 1 {
		return 2
	}
	var st struct {
		Sessions []any `json:"sessions"`
	}
	readJSONFile(args[0], &st)
	cliArgs := stripRexAutostart(args[1:])
	if slices.Equal(cliArgs, []string{"ls", "--json"}) {
		if st.Sessions == nil {
			st.Sessions = []any{}
		}
		b, _ := json.Marshal(map[string]any{"sessions": st.Sessions})
		fmt.Println(string(b))
		return 0
	}
	return 1
}

func runFakeProvSelf(args []string) int {
	if len(args) < 5 {
		return 2
	}
	versPath, logPath, name, updatedVer, shouldFail := args[0], args[1], args[2], args[3], args[4] == "true"
	cliArgs := args[5:]
	vers := map[string]string{}
	readJSONFile(versPath, &vers)
	if len(cliArgs) == 1 && cliArgs[0] == "--version" {
		fmt.Println(vers[name])
		return 0
	}
	if len(cliArgs) == 1 && cliArgs[0] == "update" {
		var logEntries []map[string]any
		readJSONFile(logPath, &logEntries)
		logEntries = append(logEntries, map[string]any{"name": name, "args": cliArgs})
		writeJSONFile(logPath, logEntries)
		if shouldFail {
			fmt.Fprintf(os.Stderr, "%s update failed\n", name)
			return 1
		}
		vers[name] = updatedVer
		writeJSONFile(versPath, vers)
		return 0
	}
	return 1
}
