package node

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/styleguide"
)

// HarnessSpec defines the canonical static metadata for one pluggable agent harness.
type HarnessSpec struct {
	ID             string
	Aliases        []string
	DisplayName    string
	DefaultBackend string
	SkillDirRel    string
	BinaryName     string
	ConfigDirsRel  []string
}

// HarnessRegistration bundles detection, capability advertisement, style targets, and adapter construction
// for a single harness so adding a new harness (e.g., pi) requires registering one implementation.
type HarnessRegistration interface {
	Spec() HarnessSpec
	DetectInstalled(home string) bool
	ProbeProfiles(ctx context.Context, pathEnv string, hasRex bool) []agents.ProviderProfile
	StyleTarget(home string) *styleguide.Target
	NewDriver(d *Daemon) ProviderDriver
}

var builtinHarnessRegistrations = []HarnessRegistration{
	claudeHarnessRegistration{},
	codexHarnessRegistration{},
	agyHarnessRegistration{},
}

// RegisteredHarnesses returns all registered node-side harness integrations.
func RegisteredHarnesses() []HarnessRegistration {
	return slices.Clone(builtinHarnessRegistrations)
}

// LookupHarness resolves a canonical harness ID or alias against registered harnesses.
func LookupHarness(raw string) (HarnessRegistration, bool) {
	norm, ok := agents.NormalizeProvider(raw)
	if !ok {
		return nil, false
	}
	for _, reg := range builtinHarnessRegistrations {
		sp := reg.Spec()
		if sp.ID == norm || slices.Contains(sp.Aliases, norm) {
			return reg, true
		}
	}
	return nil, false
}

func detectHarnessPaths(home string, sp HarnessSpec) bool {
	for _, rel := range sp.ConfigDirsRel {
		if _, err := os.Stat(filepath.Join(home, rel)); err == nil {
			return true
		}
	}
	if sp.BinaryName != "" {
		pathEnv := session.AugmentedPath(os.Getenv("PATH"), home)
		return findBinaryInPath(sp.BinaryName, pathEnv)
	}
	return false
}

func rexAvailability(cliName string, hasCLI, hasRex bool) (bool, string) {
	switch {
	case !hasCLI:
		return false, cliName + " CLI not installed"
	case !hasRex:
		return false, "rex not installed"
	default:
		return true, ""
	}
}

type claudeHarnessRegistration struct{}

func (claudeHarnessRegistration) Spec() HarnessSpec {
	return HarnessSpec{
		ID:             "claude",
		DisplayName:    "Claude",
		DefaultBackend: agents.BackendRex,
		SkillDirRel:    filepath.Join(".claude", "skills"),
		BinaryName:     "claude",
		ConfigDirsRel:  []string{".claude", ".claude.json"},
	}
}

func (r claudeHarnessRegistration) DetectInstalled(home string) bool {
	return detectHarnessPaths(home, r.Spec())
}

func (claudeHarnessRegistration) ProbeProfiles(_ context.Context, pathEnv string, hasRex bool) []agents.ProviderProfile {
	p := agents.ProfileFor("claude", agents.BackendRex)
	p.Available, p.UnavailableWhy = rexAvailability("claude", findBinaryInPath("claude", pathEnv), hasRex)
	return []agents.ProviderProfile{p}
}

func (claudeHarnessRegistration) StyleTarget(home string) *styleguide.Target {
	targets := styleguide.TargetsForHome(home, []string{"claude"})
	if len(targets) == 0 {
		return nil
	}
	return &targets[0]
}

func (claudeHarnessRegistration) NewDriver(d *Daemon) ProviderDriver {
	return &claudeDriver{daemon: d}
}

type codexHarnessRegistration struct{}

func (codexHarnessRegistration) Spec() HarnessSpec {
	return HarnessSpec{
		ID:             "codex",
		DisplayName:    "Codex",
		DefaultBackend: agents.BackendRex,
		SkillDirRel:    filepath.Join(".codex", "skills"),
		BinaryName:     "codex",
		ConfigDirsRel:  []string{".codex"},
	}
}

func (r codexHarnessRegistration) DetectInstalled(home string) bool {
	return detectHarnessPaths(home, r.Spec())
}

func (codexHarnessRegistration) ProbeProfiles(_ context.Context, pathEnv string, hasRex bool) []agents.ProviderProfile {
	p := agents.ProfileFor("codex", agents.BackendRex)
	p.Available, p.UnavailableWhy = rexAvailability("codex", findBinaryInPath("codex", pathEnv), hasRex)
	return []agents.ProviderProfile{p}
}

func (codexHarnessRegistration) StyleTarget(home string) *styleguide.Target {
	targets := styleguide.TargetsForHome(home, []string{"codex"})
	if len(targets) == 0 {
		return nil
	}
	return &targets[0]
}

func (codexHarnessRegistration) NewDriver(d *Daemon) ProviderDriver {
	return &codexDriver{daemon: d}
}

type agyHarnessRegistration struct{}

func (agyHarnessRegistration) Spec() HarnessSpec {
	return HarnessSpec{
		ID:             "antigravity",
		Aliases:        []string{"agy"},
		DisplayName:    "Antigravity",
		DefaultBackend: agents.BackendApp,
		SkillDirRel:    filepath.Join(".gemini", "config", "skills"),
		BinaryName:     "agy",
		ConfigDirsRel:  []string{".gemini"},
	}
}

func (r agyHarnessRegistration) DetectInstalled(home string) bool {
	return detectHarnessPaths(home, r.Spec())
}

func (agyHarnessRegistration) ProbeProfiles(_ context.Context, pathEnv string, hasRex bool) []agents.ProviderProfile {
	hasAgy := findBinaryInPath("agy", pathEnv)
	agyAppOK, agyAppWhy := session.AgyAppAvailable()
	hasAgentAPI := FindAgentAPIBinary() != ""

	appProf := agents.ProfileFor("antigravity", agents.BackendApp)
	appProf.Available = agyAppOK
	appProf.UnavailableWhy = agyAppWhy
	rexProf := agents.ProfileFor("antigravity", agents.BackendRex)
	rexProf.Available, rexProf.UnavailableWhy = rexAvailability("agy", hasAgy, hasRex)
	if !hasAgentAPI {
		appProf.FollowUpIdle.RequiresRuntimeCheck = true
		appProf.QueueWhileBusy.RequiresRuntimeCheck = true
		rexProf.FollowUpIdle.RequiresRuntimeCheck = true
		rexProf.QueueWhileBusy.RequiresRuntimeCheck = true
	}
	return []agents.ProviderProfile{appProf, rexProf}
}

func (agyHarnessRegistration) StyleTarget(home string) *styleguide.Target {
	targets := styleguide.TargetsForHome(home, []string{"antigravity"})
	if len(targets) == 0 {
		return nil
	}
	return &targets[0]
}

func (agyHarnessRegistration) NewDriver(d *Daemon) ProviderDriver {
	return &agyDriver{daemon: d}
}

func harnessDisplayName(harness string) string {
	if reg, ok := LookupHarness(harness); ok {
		return reg.Spec().DisplayName
	}
	return cmp.Or(strings.TrimSpace(harness), "App")
}

// buildFallbackLinks constructs one-click escape-hatch links (Open in Rex, Open in App) for a session.
func (d *Daemon) buildFallbackLinks(ts *trackedSession) []agents.FallbackLink {
	if ts == nil {
		return nil
	}
	var links []agents.FallbackLink
	if ts.backend == agents.BackendRex && d.device != "" {
		if domain := meshDomainFromAPIURL(d.apiURL); domain != "" {
			links = append(links, agents.FallbackLink{
				Kind:  "rex",
				Label: "Open in Rex",
				URL:   fmt.Sprintf("https://rex-%s.%s/", d.device, domain),
			})
		}
	}
	if u := strings.TrimSpace(ts.remoteURL); u != "" {
		links = append(links, agents.FallbackLink{
			Kind:  "app",
			Label: "Open in " + harnessDisplayName(ts.harness),
			URL:   u,
		})
	}
	return links
}
