package plugins

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// PrereqStatusOK indicates a prerequisite is satisfied on the current host.
	PrereqStatusOK = "ok"
	// PrereqStatusMissing indicates a prerequisite is missing or needs user action.
	PrereqStatusMissing = "missing"
	// PrereqStatusSkipped indicates a prerequisite does not apply to the current OS.
	PrereqStatusSkipped = "skipped"
)

// PrerequisiteResult reports the check/setup outcome for one manifest prerequisite.
type PrerequisiteResult struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Status         string `json:"status"` // ok | missing | skipped
	Optional       bool   `json:"optional"`
	Description    string `json:"description,omitempty"`
	Detail         string `json:"detail,omitempty"`
	Help           string `json:"help,omitempty"`
	BrewFormula    string `json:"brew_formula,omitempty"`
	CanAutoInstall bool   `json:"can_auto_install,omitempty"`
}

// PrereqCheckOpts configures passive or active prerequisite probing.
type PrereqCheckOpts struct {
	GOOS      string
	Passive   bool
	Runner    CmdRunner
	LookPath  func(string) (string, error)
	StatPath  func(string) (os.FileInfo, error)
	OpenRead  func(string) error
	ShellPath func(context.Context) (string, error)
}

// PrereqSetupOpts configures interactive or non-interactive prerequisite remediation.
type PrereqSetupOpts struct {
	PrereqCheckOpts
	Interactive bool
	InstallIDs  []string
	In          io.Reader
	Out         io.Writer
}

// CachedLoginShellPath returns a thread-safe function that probes the current user's login shell PATH at most once.
// As root it returns an empty PATH without executing shell startup files.
func CachedLoginShellPath() func(context.Context) (string, error) {
	var (
		mu   sync.Mutex
		done bool
		val  string
		err  error
	)
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return val, err
		}
		if os.Geteuid() == 0 {
			done = true
			return "", nil
		}
		p, pErr := paths.LoginShellPath(ctx, "", "", "")
		if pErr == nil || ctx.Err() == nil {
			val, err, done = p, pErr, true
		}
		return p, pErr
	}
}

func (o PrereqCheckOpts) withDefaults() PrereqCheckOpts {
	if strings.TrimSpace(o.GOOS) == "" {
		o.GOOS = runtime.GOOS
	}
	if o.Runner == nil {
		o.Runner = defaultCmdRunner
	}
	customLookPath := o.LookPath != nil
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	if o.StatPath == nil {
		o.StatPath = os.Stat
	}
	if o.OpenRead == nil {
		o.OpenRead = defaultOpenReadProbe
	}
	if o.ShellPath == nil && !customLookPath {
		o.ShellPath = CachedLoginShellPath()
	}
	return o
}

func defaultOpenReadProbe(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

func expandHomeTilde(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if trimmed == "~" {
				return home
			}
			return filepath.Join(home, trimmed[2:])
		}
	}
	return trimmed
}

var prereqFallbackBinaryDirs = []string{
	"/opt/homebrew/bin",
	"/opt/homebrew/sbin",
	"/usr/local/bin",
	"/usr/local/sbin",
	"~/.local/bin",
	"/usr/sbin",
	"/sbin",
}

func resolvePrereqBinary(ctx context.Context, name string, opts PrereqCheckOpts) (string, bool) {
	if p, err := opts.LookPath(name); err == nil && p != "" {
		return p, true
	}
	for _, dir := range prereqFallbackBinaryDirs {
		cand := expandHomeTilde(filepath.Join(dir, name))
		if info, err := opts.StatPath(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	if opts.ShellPath != nil {
		if shellPath, err := opts.ShellPath(ctx); err == nil && shellPath != "" {
			for dir := range strings.SplitSeq(shellPath, string(os.PathListSeparator)) {
				dir = strings.TrimSpace(dir)
				if dir == "" {
					continue
				}
				cand := expandHomeTilde(filepath.Join(dir, name))
				if info, err := opts.StatPath(cand); err == nil && !info.IsDir() {
					return cand, true
				}
			}
		}
	}
	return "", false
}

func resolvePluginRuntimeBinary(inst InstalledPlugin) string {
	argv, err := ResolveServiceCommand(inst)
	if err != nil || len(argv) == 0 {
		return ""
	}
	return argv[0]
}

func cacheShellPathFn(fn func(context.Context) (string, error)) func(context.Context) (string, error) {
	if fn == nil {
		return nil
	}
	var (
		done bool
		val  string
		err  error
	)
	return func(ctx context.Context) (string, error) {
		if done {
			return val, err
		}
		val, err = fn(ctx)
		done = true
		return val, err
	}
}

// CheckPrerequisites evaluates all manifest prerequisites for the current host OS.
// When opts.Passive is true, checks never mutate host state or trigger macOS Automation consent popups.
func CheckPrerequisites(ctx context.Context, inst InstalledPlugin, opts PrereqCheckOpts) []PrerequisiteResult {
	specs := inst.Manifest.Prerequisites
	if len(specs) == 0 {
		return nil
	}
	opts = opts.withDefaults()
	opts.ShellPath = cacheShellPathFn(opts.ShellPath)
	brewChecked := false
	brewFound := false
	hasBrew := func() bool {
		if !brewChecked {
			brewChecked = true
			_, brewFound = resolvePrereqBinary(ctx, "brew", opts)
		}
		return brewFound
	}
	runtimeBin := resolvePluginRuntimeBinary(inst)

	out := make([]PrerequisiteResult, 0, len(specs))
	for _, spec := range specs {
		res := PrerequisiteResult{
			ID:          spec.ID,
			Kind:        spec.Kind,
			Optional:    spec.Optional,
			Description: spec.Description,
			Help:        spec.Help,
			BrewFormula: spec.BrewFormula,
		}
		if !SupportsOS(spec.OS, opts.GOOS) {
			res.Status = PrereqStatusSkipped
			res.Detail = fmt.Sprintf("not required on %s", opts.GOOS)
			out = append(out, res)
			continue
		}

		switch spec.Kind {
		case PrereqKindBinary:
			if binPath, ok := resolvePrereqBinary(ctx, spec.Name, opts); ok {
				res.Status = PrereqStatusOK
				res.Detail = binPath
			} else {
				res.Status = PrereqStatusMissing
				res.CanAutoInstall = spec.BrewFormula != "" && hasBrew()
				res.Detail = fmt.Sprintf("%s not found in PATH", spec.Name)
			}

		case PrereqKindMacOSFullDiskAccess:
			probe := expandHomeTilde(cmp.Or(spec.ProbePath, defaultIMessageProbePath))
			info, sErr := opts.StatPath(probe)
			if sErr != nil {
				if errors.Is(sErr, os.ErrPermission) {
					res.Status = PrereqStatusMissing
					res.Detail = buildFDADetail(probe, runtimeBin, sErr)
				} else {
					res.Status = PrereqStatusMissing
					res.Detail = fmt.Sprintf("probe path not found at %s (%v)", probe, sErr)
				}
			} else if info.IsDir() {
				res.Status = PrereqStatusMissing
				res.Detail = fmt.Sprintf("probe path %s is a directory", probe)
			} else if rErr := opts.OpenRead(probe); rErr != nil {
				res.Status = PrereqStatusMissing
				res.Detail = buildFDADetail(probe, runtimeBin, rErr)
			} else {
				res.Status = PrereqStatusOK
				res.Detail = fmt.Sprintf("readable (%s)", probe)
			}

		case PrereqKindMacOSAutomation:
			appFound := false
			for _, dir := range []string{"/System/Applications", "/Applications"} {
				cand := filepath.Join(dir, spec.App+".app")
				if info, err := opts.StatPath(cand); err == nil && info.IsDir() {
					appFound = true
					break
				}
			}
			switch {
			case !appFound:
				res.Status = PrereqStatusMissing
				res.Detail = fmt.Sprintf("%s.app not found in /System/Applications or /Applications", spec.App)
			case opts.Passive:
				res.Status = PrereqStatusOK
				res.Detail = fmt.Sprintf("%s.app found (run `fleet plugin setup %s` to verify Automation)", spec.App, inst.Manifest.Name)
			default:
				script := buildAutomationProbeScript(spec.App)
				pCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				_, stderr, err := opts.Runner(pCtx, nil, "osascript", "-e", script)
				cancel()
				if err != nil {
					msg := cmp.Or(strings.TrimSpace(string(stderr)), err.Error())
					res.Status = PrereqStatusMissing
					res.Detail = fmt.Sprintf("Automation for %s failed: %s", spec.App, msg)
				} else {
					res.Status = PrereqStatusOK
					res.Detail = fmt.Sprintf("Automation granted for %s", spec.App)
				}
			}
		}

		out = append(out, res)
	}
	return out
}

func buildFDADetail(probe, runtimeBin string, err error) string {
	target := cmp.Or(runtimeBin, "plugin runtime binary")
	return fmt.Sprintf("cannot read %s (%v); grant Full Disk Access to %s", probe, err, target)
}

func buildAutomationProbeScript(app string) string {
	if strings.EqualFold(strings.TrimSpace(app), "Messages") {
		return `tell application "Messages" to count of services`
	}
	return fmt.Sprintf(`tell application %q to name`, app)
}

// InstallBinaryPrerequisite installs a validated binary prerequisite via Homebrew (`brew install <formula>`).
func InstallBinaryPrerequisite(ctx context.Context, spec PrerequisiteSpec, runner CmdRunner) error {
	if spec.Kind != PrereqKindBinary {
		return fmt.Errorf("prerequisite %q is not a binary prerequisite", spec.ID)
	}
	formula := strings.TrimSpace(spec.BrewFormula)
	if formula == "" || !prereqBrewFormulaPattern.MatchString(formula) {
		return fmt.Errorf("prerequisite %q has no valid brew_formula", spec.ID)
	}
	if runner == nil {
		runner = defaultCmdRunner
	}
	_, errOut, err := runner(ctx, nil, "brew", "install", formula)
	if err != nil {
		msg := cmp.Or(strings.TrimSpace(string(errOut)), err.Error())
		return fmt.Errorf("brew install %s failed: %s", formula, msg)
	}
	return nil
}

// SetupPrerequisites checks prerequisites and optionally prompts/installs/guides fixes for missing items.
func SetupPrerequisites(ctx context.Context, inst InstalledPlugin, opts PrereqSetupOpts) ([]PrerequisiteResult, error) {
	specs := inst.Manifest.Prerequisites
	if len(specs) == 0 {
		return nil, nil
	}
	checkOpts := opts.withDefaults()
	results := CheckPrerequisites(ctx, inst, checkOpts)

	specByID := make(map[string]PrerequisiteSpec, len(specs))
	for _, s := range specs {
		specByID[s.ID] = s
	}

	if !opts.Interactive {
		return setupPrerequisitesNonInteractive(ctx, inst, checkOpts, results, specByID, opts.InstallIDs)
	}
	if opts.In == nil || opts.Out == nil {
		return results, nil
	}

	reader := bufio.NewReader(opts.In)
	runtimeBin := resolvePluginRuntimeBinary(inst)
	for _, res := range results {
		if res.Status != PrereqStatusMissing {
			continue
		}
		if err := setupPrerequisiteInteractive(ctx, specByID[res.ID], res, runtimeBin, reader, opts.Out, checkOpts.Runner); err != nil {
			return results, err
		}
	}
	return CheckPrerequisites(ctx, inst, checkOpts), nil
}

func setupPrerequisitesNonInteractive(
	ctx context.Context,
	inst InstalledPlugin,
	checkOpts PrereqCheckOpts,
	results []PrerequisiteResult,
	specByID map[string]PrerequisiteSpec,
	installIDs []string,
) ([]PrerequisiteResult, error) {
	if len(installIDs) == 0 {
		return results, nil
	}
	wantInstall := make(map[string]bool, len(installIDs))
	for _, id := range installIDs {
		wantInstall[strings.ToLower(strings.TrimSpace(id))] = true
	}
	for _, res := range results {
		if res.Status != PrereqStatusMissing || !wantInstall[res.ID] {
			continue
		}
		spec := specByID[res.ID]
		if spec.Kind == PrereqKindBinary && spec.BrewFormula != "" {
			if err := InstallBinaryPrerequisite(ctx, spec, checkOpts.Runner); err != nil {
				return results, err
			}
		}
	}
	return CheckPrerequisites(ctx, inst, checkOpts), nil
}

func setupPrerequisiteInteractive(
	ctx context.Context,
	spec PrerequisiteSpec,
	res PrerequisiteResult,
	runtimeBin string,
	reader *bufio.Reader,
	out io.Writer,
	runner CmdRunner,
) error {
	switch spec.Kind {
	case PrereqKindBinary:
		if !res.CanAutoInstall {
			if spec.Help != "" {
				_, _ = fmt.Fprintf(out, "  [%s] %s\n", spec.ID, spec.Help)
			}
			return nil
		}
		ok, err := promptYesNo(reader, out, fmt.Sprintf("Install %s via Homebrew (`brew install %s`)? [Y/n]: ", spec.Name, spec.BrewFormula), true)
		if err != nil {
			return err
		}
		if ok {
			if iErr := InstallBinaryPrerequisite(ctx, spec, runner); iErr != nil {
				_, _ = fmt.Fprintf(out, "  [warn] %v\n", iErr)
			}
		}
		return nil

	case PrereqKindMacOSFullDiskAccess:
		_, _ = fmt.Fprintf(out, "  [%s] %s\n", spec.ID, res.Detail)
		if runtimeBin != "" {
			_, _ = fmt.Fprintf(out, "  Grant Full Disk Access to: %s\n", runtimeBin)
		}
		if spec.Help != "" {
			_, _ = fmt.Fprintf(out, "  Hint: %s\n", spec.Help)
		}
		openOK, err := promptYesNo(reader, out, "Open macOS Full Disk Access settings now? [Y/n]: ", true)
		if err != nil {
			return err
		}
		if openOK {
			_, _, _ = runner(ctx, nil, "open", "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles")
		}
		_, _ = fmt.Fprint(out, "Press Enter after granting Full Disk Access (or type 's' to skip): ")
		_, _ = reader.ReadString('\n')
		return nil

	case PrereqKindMacOSAutomation:
		_, _ = fmt.Fprintf(out, "  [%s] %s\n", spec.ID, res.Detail)
		if spec.Help != "" {
			_, _ = fmt.Fprintf(out, "  Hint: %s\n", spec.Help)
		}
		openOK, err := promptYesNo(reader, out, fmt.Sprintf("Open macOS Automation settings for %s? [Y/n]: ", spec.App), true)
		if err != nil {
			return err
		}
		if openOK {
			_, _, _ = runner(ctx, nil, "open", "x-apple.systempreferences:com.apple.preference.security?Privacy_Automation")
		}
		_, _ = fmt.Fprint(out, "Press Enter after granting Automation permission (or type 's' to skip): ")
		_, _ = reader.ReadString('\n')
		return nil
	}
	return nil
}

func promptYesNo(reader *bufio.Reader, out io.Writer, prompt string, defaultYes bool) (bool, error) {
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return false, err
	}
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans == "" {
		return defaultYes, nil
	}
	return ans == "y" || ans == "yes", nil
}
