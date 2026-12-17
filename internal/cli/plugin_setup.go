package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func runPluginOnboard(
	stateDir string,
	inst plugins.InstalledPlugin,
	vault, item, profile string,
	setupAWS, forceRotate, interactive bool,
	overrides map[string]string,
	cio *IO,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if inst.Manifest.Secrets != nil || len(inst.Manifest.Prerequisites) == 0 {
		sum, err := plugins.OnboardSecrets(ctx, stateDir, inst, plugins.OnboardOpts{
			Vault:       vault,
			Item:        item,
			Profile:     profile,
			SetupAWS:    setupAWS,
			ForceRotate: forceRotate,
			Interactive: interactive,
			Overrides:   overrides,
			In:          cio.Stdin,
			Out:         cio.Stdout,
		})
		if err != nil {
			return err
		}
		profNote := ""
		if sum.Profile != "" {
			profNote = " profile=" + sum.Profile
		}
		cio.info(fmt.Sprintf("onboarded op://%s/%s%s (written=%d preserved=%d generated=%d aws=%d)",
			sum.Vault, sum.Item, profNote, len(sum.WrittenFields), len(sum.PreservedFields), len(sum.GeneratedFields), len(sum.AWSFields)))
		if inst.Dir != "" && (strings.TrimSpace(vault) != "" || strings.TrimSpace(item) != "") {
			if uErr := plugins.UpdateManifestSecretsTarget(stateDir, inst.Manifest.Name, vault, item); uErr != nil {
				return fmt.Errorf("persist secrets target override: %w", uErr)
			}
		}
		if inst.Dir != "" && sum.Profile != "" {
			if pErr := plugins.AddManifestSecretsProfiles(stateDir, inst.Manifest.Name, sum.Profile); pErr != nil {
				return fmt.Errorf("persist secrets profile: %w", pErr)
			}
		}
	}

	if len(inst.Manifest.Prerequisites) > 0 {
		prereqs, pErr := plugins.SetupPrerequisites(ctx, inst, plugins.PrereqSetupOpts{
			Interactive: interactive,
			In:          cio.Stdin,
			Out:         cio.Stdout,
		})
		if pErr != nil {
			return pErr
		}
		printPrerequisiteResults(cio, inst.Manifest.Name, prereqs)
	}
	return nil
}

func printPrerequisiteResults(cio *IO, pluginName string, prereqs []plugins.PrerequisiteResult) {
	for _, pr := range prereqs {
		switch pr.Status {
		case plugins.PrereqStatusOK:
			cio.printf("  OK   prereq %s (%s): %s\n", pr.ID, pr.Kind, pr.Detail)
		case plugins.PrereqStatusSkipped:
			cio.printf("  SKIP prereq %s (%s): %s\n", pr.ID, pr.Kind, pr.Detail)
		case plugins.PrereqStatusMissing:
			level := "WARN"
			if !pr.Optional {
				level = "FAIL"
			}
			cio.printf("  %s prereq %s (%s) [%s]: %s\n", level, pr.ID, pr.Kind, pluginName, pr.Detail)
			if pr.Help != "" {
				cio.printf("       hint: %s\n", pr.Help)
			}
		}
	}
}

func isLocalLoopbackAPI(api string) bool {
	u, err := url.Parse(strings.TrimSpace(api))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func cmdPluginSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("plugin setup", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "fleet state directory (~/.fleet)")
	setupAWS := fs.Bool("setup-aws", false, "provision AWS CFN/SSM/IAM credentials into 1Password")
	vault := fs.String("vault", "", "override 1Password vault name")
	item := fs.String("item", "", "override 1Password item title")
	profile := fs.String("profile", "", "optional secrets profile prefix (e.g. work, personal)")
	forceRotate := fs.Bool("force-rotate", false, "rotate generated/IAM credentials even if already present")
	nonInteractive := fs.Bool("non-interactive", false, "do not prompt for missing secrets")
	overrides := make(kvSetFlag)
	fs.Var(overrides, "set", "override a 1Password field or env value (field=value, repeatable)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New("usage: fleet plugin setup [options] <name|github:owner/repo[@tag]>")
	}
	target := strings.TrimSpace(pos[0])
	if strings.TrimSpace(*stateDir) == "" {
		api, aErr := client.ResolveAPI("")
		if aErr != nil {
			return aErr
		}
		return runRemotePluginSetup(api, target, *vault, *item, *profile, *setupAWS, *forceRotate, !*nonInteractive, true, overrides, cio)
	}
	sd := resolvePluginStateDir(*stateDir)
	var inst plugins.InstalledPlugin
	if bName, _, isBuiltin := plugins.ParseBuiltinRef(target); isBuiltin {
		if existing, lErr := plugins.LoadOne(sd, bName); lErr == nil {
			inst = existing
		} else {
			mf, bErr := plugins.BuiltinManifest(bName, "latest", "")
			if bErr != nil {
				return bErr
			}
			inst = plugins.InstalledPlugin{Manifest: mf}
		}
	} else if _, _, isGH := plugins.ParseSourceRef(target); isGH {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		m, mErr := plugins.FetchReleaseManifest(ctx, target, nil)
		cancel()
		if mErr != nil {
			return mErr
		}
		inst = plugins.InstalledPlugin{Manifest: m}
	} else {
		inst, err = plugins.LoadOne(sd, target)
		if err != nil {
			return err
		}
	}
	return runPluginOnboard(sd, inst, *vault, *item, *profile, *setupAWS, *forceRotate, !*nonInteractive, overrides, cio)
}

func runRemotePluginSetup(
	api, target, vault, item, profile string,
	setupAWS, forceRotate, interactive, startService bool,
	overrides map[string]string,
	cio *IO,
) error {
	merged := make(map[string]string, len(overrides))
	maps.Copy(merged, overrides)

	callSetup := func(installPrereqs []string) (plugins.OnboardSummary, []plugins.PrerequisiteResult, error) {
		var resp struct {
			Summary       plugins.OnboardSummary       `json:"summary"`
			Prerequisites []plugins.PrerequisiteResult `json:"prerequisites"`
		}
		err := client.Call(api, http.MethodPost, "/v1/plugins/setup", map[string]any{
			"target":                target,
			"vault":                 vault,
			"item":                  item,
			"profile":               profile,
			"setup_aws":             setupAWS,
			"force_rotate":          forceRotate,
			"overrides":             merged,
			"start_service":         startService,
			"install_prerequisites": installPrereqs,
		}, 3*time.Minute, nil, &resp)
		return resp.Summary, resp.Prerequisites, err
	}

	sum, prereqs, err := callSetup(nil)
	if err != nil {
		if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.StatusCode == http.StatusUnprocessableEntity && interactive && cio.Stdin != nil {
			var missing struct {
				MissingFields []plugins.SecretFieldSpec `json:"missing_fields"`
			}
			if json.Unmarshal(apiErr.RawBody, &missing) == nil && len(missing.MissingFields) > 0 {
				prompted, pErr := plugins.PromptMissingFields(missing.MissingFields, cio.Stdin, cio.Stdout)
				if pErr != nil {
					return pErr
				}
				for k, v := range prompted {
					if strings.TrimSpace(v) != "" {
						merged[k] = v
					}
				}
				sum, prereqs, err = callSetup(nil)
			}
		}
	}
	if err != nil {
		return err
	}
	if sum.Vault != "" || sum.Item != "" {
		profNote := ""
		if sum.Profile != "" {
			profNote = " profile=" + sum.Profile
		}
		cio.info(fmt.Sprintf("onboarded op://%s/%s%s (written=%d preserved=%d generated=%d aws=%d)",
			sum.Vault, sum.Item, profNote, len(sum.WrittenFields), len(sum.PreservedFields), len(sum.GeneratedFields), len(sum.AWSFields)))
	}

	if len(prereqs) > 0 {
		return setupRemotePrerequisites(api, target, prereqs, interactive, cio, callSetup)
	}
	return nil
}

func setupRemotePrerequisites(
	api, target string,
	prereqs []plugins.PrerequisiteResult,
	interactive bool,
	cio *IO,
	callSetup func([]string) (plugins.OnboardSummary, []plugins.PrerequisiteResult, error),
) error {
	if interactive && cio.Stdin != nil && isLocalLoopbackAPI(api) {
		if localInst, lErr := plugins.LoadOne(paths.StateDir(), target); lErr == nil && len(localInst.Manifest.Prerequisites) > 0 {
			pCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			localResults, sErr := plugins.SetupPrerequisites(pCtx, localInst, plugins.PrereqSetupOpts{
				Interactive: true,
				In:          cio.Stdin,
				Out:         cio.Stdout,
			})
			cancel()
			if sErr != nil {
				return sErr
			}
			printPrerequisiteResults(cio, localInst.Manifest.Name, localResults)
			return nil
		}
	}

	if interactive && cio.Stdin != nil {
		var toInstall []string
		reader := bufio.NewReader(cio.Stdin)
		for _, pr := range prereqs {
			if pr.Status != plugins.PrereqStatusMissing || !pr.CanAutoInstall {
				continue
			}
			cio.printf("Install %s on lighthouse via Homebrew (`brew install %s`)? [Y/n]: ", pr.ID, pr.BrewFormula)
			line, _ := reader.ReadString('\n')
			ans := strings.ToLower(strings.TrimSpace(line))
			if ans == "" || ans == "y" || ans == "yes" {
				toInstall = append(toInstall, pr.ID)
			}
		}
		if len(toInstall) > 0 {
			_, updatedPrereqs, iErr := callSetup(toInstall)
			if iErr != nil {
				cio.printf("  [warn] prerequisite install on lighthouse failed: %v\n", iErr)
			} else {
				prereqs = updatedPrereqs
			}
		}
	}
	printPrerequisiteResults(cio, target, prereqs)
	for _, pr := range prereqs {
		if pr.Status == plugins.PrereqStatusMissing && (pr.Kind == plugins.PrereqKindMacOSFullDiskAccess || pr.Kind == plugins.PrereqKindMacOSAutomation) {
			cio.printf("  Note: run `fleet plugin setup %s` directly on the lighthouse macOS GUI session to configure macOS permissions interactively.\n", target)
			break
		}
	}
	return nil
}
