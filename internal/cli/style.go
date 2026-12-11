package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/mcpinstall"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/styleguide"
)

var styleStdinIsTTY = defaultStyleIsTTY

func defaultStyleIsTTY(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func styleUsageText() string {
	return `usage: fleet style <subcommand> [options]

Subcommands:
  show       Print the canonical style guide from the lighthouse (or --file)
  set        Update the canonical style guide on the lighthouse (admin)
  edit       Edit the canonical style guide in $EDITOR and push to lighthouse (admin)
  check      Check machine-level harness configs for drift or conflicts
  diff       Show unified diffs for machine-level harness configs
  install    Install the style guide into ~/.claude, ~/.codex, and Antigravity
  uninstall  Remove Fleet-managed style blocks/plugin from local harnesses
`
}

type styleGuideResponse struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
	Bytes   int    `json:"bytes"`
}

func fetchCanonicalStyleGuide(filePath string) (styleGuideResponse, error) {
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return styleGuideResponse{}, err
		}
		norm, err := styleguide.Normalize(string(raw))
		if err != nil {
			return styleGuideResponse{}, err
		}
		return styleGuideResponse{
			Path:    filePath,
			Content: norm,
			SHA256:  styleguide.SHA256Hex(norm),
			Bytes:   len(norm),
		}, nil
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return styleGuideResponse{}, err
	}
	var resp styleGuideResponse
	if err := client.Call(api, http.MethodGet, "/v1/style-guide", nil, 15*time.Second, nil, &resp); err != nil {
		return styleGuideResponse{}, err
	}
	return resp, nil
}

func pushCanonicalStyleGuide(content string) (styleGuideResponse, error) {
	norm, err := styleguide.Normalize(content)
	if err != nil {
		return styleGuideResponse{}, err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return styleGuideResponse{}, err
	}
	var resp styleGuideResponse
	if err := client.Call(api, http.MethodPut, "/v1/style-guide", map[string]string{"content": norm}, 15*time.Second, nil, &resp); err != nil {
		return styleGuideResponse{}, err
	}
	return resp, nil
}

func resolveStyleTargets(homeFlag, harnessFlag string, all bool) ([]styleguide.Target, error) {
	home := homeFlag
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	var harnesses []string
	if strings.TrimSpace(harnessFlag) != "" {
		seen := map[string]bool{}
		for part := range strings.SplitSeq(harnessFlag, ",") {
			h := strings.ToLower(strings.TrimSpace(part))
			if h == "agy" {
				h = "antigravity"
			}
			if h == "" {
				continue
			}
			if !paths.ValidHarness(h) {
				return nil, fmt.Errorf("unknown harness %q (expected claude, codex, or antigravity)", h)
			}
			if !seen[h] {
				seen[h] = true
				harnesses = append(harnesses, h)
			}
		}
	} else {
		harnesses = mcpinstall.DetectHarnesses(home, all)
	}
	if len(harnesses) == 0 {
		return nil, errors.New("no supported harnesses detected in home directory (pass --all or --harness claude,codex,antigravity)")
	}
	return styleguide.TargetsForHome(home, harnesses), nil
}

func launchStyleEditor(cio *IO, initial string) (string, bool, error) {
	tmp, err := os.CreateTemp("", "fleet-style-*.md")
	if err != nil {
		return "", false, err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.WriteString(initial); err != nil {
		_ = tmp.Close()
		return "", false, err
	}
	if err := tmp.Close(); err != nil {
		return "", false, err
	}

	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi")
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		parts = []string{"vi"}
	}
	cmd := exec.Command(parts[0], append(parts[1:], tmpPath)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = cio.Stdin, cio.Stdout, cio.Stderr
	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("editor failed: %w", err)
	}
	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", false, err
	}
	return string(edited), string(edited) != initial, nil
}

func printPlanConflicts(cio *IO, p styleguide.Plan) {
	for _, c := range p.Conflicts {
		loc := c.Path
		if c.Line > 0 {
			loc = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		cio.printf("  conflict [%s] %s: %s\n", c.Kind, loc, c.Message)
		if c.Snippet != "" {
			cio.printf("    %s\n", c.Snippet)
		}
	}
	if p.Target.ChezmoiPath != "" {
		cio.printf("  note: chezmoi tracks %s (run `chezmoi re-add %s` after changes)\n", p.Target.ChezmoiPath, p.Target.Path)
	}
}

func printChezmoiNotice(cio *IO, modified []styleguide.Target) {
	var pathsToAdd []string
	for _, t := range modified {
		if t.ChezmoiPath != "" {
			pathsToAdd = append(pathsToAdd, t.Path)
		}
	}
	if len(pathsToAdd) > 0 {
		cio.printf("\nChezmoi reminder: run `chezmoi re-add %s` to keep dotfiles in sync.\n", strings.Join(pathsToAdd, " "))
	}
}

func cmdStyleShow(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style show", flag.ContinueOnError)
	filePath := fs.String("file", "", "read style guide from a local file instead of lighthouse")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	resp, err := fetchCanonicalStyleGuide(*filePath)
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	_, _ = io.WriteString(cio.Stdout, resp.Content)
	return nil
}

func shortSHA256(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func cmdStyleSet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style set", flag.ContinueOnError)
	filePath := fs.String("file", "", "read style guide content from local file")
	fromStdin := fs.Bool("stdin", false, "read style guide content from stdin")
	resetDefault := fs.Bool("reset-default", false, "reset lighthouse style guide to built-in default")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}

	var content string
	switch {
	case *resetDefault:
		if len(pos) > 0 || *filePath != "" || *fromStdin {
			return errors.New("--reset-default cannot be combined with positional content, --file, or --stdin")
		}
		content = styleguide.DefaultGuide
	case *filePath != "":
		if len(pos) > 0 || *fromStdin {
			return errors.New("--file cannot be combined with positional content or --stdin")
		}
		raw, readErr := os.ReadFile(*filePath)
		if readErr != nil {
			return readErr
		}
		content = string(raw)
	case *fromStdin:
		if len(pos) > 0 {
			return errors.New("--stdin cannot be combined with positional content")
		}
		raw, readErr := io.ReadAll(cio.Stdin)
		if readErr != nil {
			return readErr
		}
		content = string(raw)
	case len(pos) == 1:
		content = pos[0]
	default:
		return errors.New("usage: fleet style set [BODY] [--file PATH | --stdin | --reset-default] [--json]")
	}

	resp, err := pushCanonicalStyleGuide(content)
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	cio.printf("updated %s (%d bytes, sha256:%s)\n", resp.Path, resp.Bytes, shortSHA256(resp.SHA256))
	return nil
}

func cmdStyleEdit(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("style edit", args); err != nil {
		return err
	}
	cur, err := fetchCanonicalStyleGuide("")
	if err != nil {
		return err
	}
	edited, changed, err := launchStyleEditor(cio, cur.Content)
	if err != nil {
		return err
	}
	if !changed {
		cio.printf("no changes\n")
		return nil
	}
	resp, err := pushCanonicalStyleGuide(edited)
	if err != nil {
		return err
	}
	cio.printf("updated %s (%d bytes, sha256:%s)\n", resp.Path, resp.Bytes, shortSHA256(resp.SHA256))
	return nil
}

func inspectStylePlans(homeFlag, harnessFlag, fileFlag string, all bool) (styleGuideResponse, []styleguide.Plan, error) {
	targets, err := resolveStyleTargets(homeFlag, harnessFlag, all)
	if err != nil {
		return styleGuideResponse{}, nil, err
	}
	guide, err := fetchCanonicalStyleGuide(fileFlag)
	if err != nil {
		return styleGuideResponse{}, nil, err
	}
	plans := make([]styleguide.Plan, 0, len(targets))
	for _, t := range targets {
		p, err := styleguide.Inspect(t, guide.Content)
		if err != nil {
			return styleGuideResponse{}, nil, err
		}
		plans = append(plans, p)
	}
	return guide, plans, nil
}

func cmdStyleCheck(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style check", flag.ContinueOnError)
	harnessFlag := fs.String("harness", "", "comma-separated harnesses (claude,codex,antigravity)")
	all := fs.Bool("all", false, "include all harnesses even if not yet detected")
	filePath := fs.String("file", "", "compare against a local style guide file instead of lighthouse")
	homeFlag := fs.String("home", "", "override target home directory")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	guide, plans, err := inspectStylePlans(*homeFlag, *harnessFlag, *filePath, *all)
	if err != nil {
		return err
	}
	issues := 0
	for _, p := range plans {
		if p.Status != styleguide.StatusUpToDate || len(p.Conflicts) > 0 {
			issues++
		}
	}
	if *jsonOut {
		if err := writeJSONOut(cio.Stdout, map[string]any{
			"source": guide.Path,
			"sha256": guide.SHA256,
			"plans":  plans,
			"issues": issues,
		}); err != nil {
			return err
		}
		if issues > 0 {
			return fmt.Errorf("%d target(s) need attention", issues)
		}
		return nil
	}

	rows := [][]string{{"HARNESS", "STATUS", "CONFLICTS", "PATH"}}
	for _, p := range plans {
		rows = append(rows, []string{
			p.Target.Harness,
			string(p.Status),
			fmt.Sprintf("%d", len(p.Conflicts)),
			p.Target.Path,
		})
	}
	printTable(cio.Stdout, rows)
	for _, p := range plans {
		if len(p.Conflicts) > 0 || p.Target.ChezmoiPath != "" {
			cio.printf("\n[%s]\n", p.Target.Harness)
			printPlanConflicts(cio, p)
		}
	}
	if issues > 0 {
		return fmt.Errorf("%d target(s) out of sync or have conflicts", issues)
	}
	return nil
}

func cmdStyleDiff(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style diff", flag.ContinueOnError)
	harnessFlag := fs.String("harness", "", "comma-separated harnesses (claude,codex,antigravity)")
	all := fs.Bool("all", false, "include all harnesses even if not yet detected")
	filePath := fs.String("file", "", "compare against a local style guide file instead of lighthouse")
	homeFlag := fs.String("home", "", "override target home directory")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	_, plans, err := inspectStylePlans(*homeFlag, *harnessFlag, *filePath, *all)
	if err != nil {
		return err
	}
	anyPrinted := false
	for _, p := range plans {
		if len(p.Conflicts) > 0 {
			cio.printf("==> %s (%s)\n", p.Target.Harness, p.Status)
			printPlanConflicts(cio, p)
			anyPrinted = true
		}
		if p.Diff != "" {
			_, _ = io.WriteString(cio.Stdout, p.Diff)
			anyPrinted = true
		}
	}
	if !anyPrinted {
		cio.printf("all targets are up to date\n")
	}
	return nil
}

type conflictResolution uint8

const (
	resolveSkip conflictResolution = iota
	resolveApply
	resolveQuit
)

func resolveConflictInteractive(cio *IO, p styleguide.Plan) (string, conflictResolution, error) {
	for {
		cio.printf("Resolve %s? [a]pply / [e]dit merged file / [s]kip / [q]uit: ", p.Target.Harness)
		line, err := cio.stdinReader().ReadString('\n')
		if err != nil && len(line) == 0 {
			return "", resolveQuit, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "a", "apply":
			return p.ProposedContent, resolveApply, nil
		case "s", "skip", "":
			return "", resolveSkip, nil
		case "q", "quit":
			return "", resolveQuit, nil
		case "e", "edit":
			edited, _, editErr := launchStyleEditor(cio, p.ProposedContent)
			if editErr != nil {
				return "", resolveSkip, editErr
			}
			if valErr := styleguide.ValidateMergedMarkers(p.Target, edited); valErr != nil {
				cio.printf("invalid merged file: %v\n", valErr)
				continue
			}
			return edited, resolveApply, nil
		default:
			cio.printf("enter a, e, s, or q\n")
		}
	}
}

func applyInstallPlan(cio *IO, p styleguide.Plan, dryRun, force, backup bool) (applied, quit bool, err error) {
	if p.Status == styleguide.StatusMalformed {
		printPlanConflicts(cio, p)
		return false, false, fmt.Errorf("%s has malformed Fleet markers; fix %s manually before installing", p.Target.Harness, p.Target.Path)
	}
	if !p.NeedsWrite {
		cio.printf("%s: up to date (%s)\n", p.Target.Harness, p.Target.Path)
		if len(p.Conflicts) > 0 {
			printPlanConflicts(cio, p)
		}
		return false, false, nil
	}

	contentToWrite := p.ProposedContent
	if len(p.Conflicts) > 0 && !force {
		cio.printf("\n==> %s: %s (%s)\n", p.Target.Harness, p.Status, p.Target.Path)
		printPlanConflicts(cio, p)
		if p.Diff != "" {
			_, _ = io.WriteString(cio.Stdout, p.Diff)
		}
		if dryRun {
			return false, false, nil
		}
		if !styleStdinIsTTY(cio.Stdin) {
			return false, false, fmt.Errorf("%s has conflicts; run interactively to resolve or pass --force", p.Target.Harness)
		}
		var res conflictResolution
		contentToWrite, res, err = resolveConflictInteractive(cio, p)
		if err != nil {
			return false, false, err
		}
		switch res {
		case resolveQuit:
			return false, true, nil
		case resolveSkip:
			cio.printf("%s: skipped\n", p.Target.Harness)
			return false, false, nil
		case resolveApply:
		}
	}

	if dryRun {
		cio.printf("==> %s: would update %s (%s)\n", p.Target.Harness, p.Target.Path, p.Status)
		if p.Diff != "" {
			_, _ = io.WriteString(cio.Stdout, p.Diff)
		}
		return false, false, nil
	}
	if err := styleguide.Apply(p.Target, contentToWrite, backup); err != nil {
		return false, false, err
	}
	cio.printf("%s: installed (%s)\n", p.Target.Harness, p.Target.Path)
	return true, false, nil
}

func cmdStyleInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style install", flag.ContinueOnError)
	harnessFlag := fs.String("harness", "", "comma-separated harnesses (claude,codex,antigravity)")
	all := fs.Bool("all", false, "include all harnesses even if not yet detected")
	filePath := fs.String("file", "", "install from a local style guide file instead of lighthouse")
	homeFlag := fs.String("home", "", "override target home directory")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
	force := fs.Bool("force", false, "apply even when drift or existing style conflicts are detected")
	yes := fs.Bool("yes", false, "alias for --force")
	backup := fs.Bool("backup", false, "save .fleet-style.bak before modifying an existing file")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	_, plans, err := inspectStylePlans(*homeFlag, *harnessFlag, *filePath, *all)
	if err != nil {
		return err
	}

	autoForce := *force || *yes
	var modified []styleguide.Target
	var errs []string
	for _, p := range plans {
		applied, quit, applyErr := applyInstallPlan(cio, p, *dryRun, autoForce, *backup)
		if applyErr != nil {
			errs = append(errs, applyErr.Error())
			continue
		}
		if applied {
			modified = append(modified, p.Target)
		}
		if quit {
			break
		}
	}
	printChezmoiNotice(cio, modified)
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func cmdStyleUninstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("style uninstall", flag.ContinueOnError)
	harnessFlag := fs.String("harness", "", "comma-separated harnesses (claude,codex,antigravity)")
	all := fs.Bool("all", false, "include all harnesses even if not yet detected")
	homeFlag := fs.String("home", "", "override target home directory")
	dryRun := fs.Bool("dry-run", false, "preview removal without modifying files")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	targets, err := resolveStyleTargets(*homeFlag, *harnessFlag, *all)
	if err != nil {
		return err
	}
	var modified []styleguide.Target
	for _, t := range targets {
		changed, diff, err := styleguide.Uninstall(t, *dryRun)
		if err != nil {
			return err
		}
		if !changed {
			cio.printf("%s: not installed\n", t.Harness)
			continue
		}
		if *dryRun {
			cio.printf("==> %s: would remove from %s\n", t.Harness, t.Path)
			if diff != "" {
				_, _ = io.WriteString(cio.Stdout, diff)
			}
			continue
		}
		cio.printf("%s: removed (%s)\n", t.Harness, t.Path)
		modified = append(modified, t)
	}
	printChezmoiNotice(cio, modified)
	return nil
}

func cmdStyle(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, styleUsageText())
		return nil
	}
	switch args[0] {
	case "show":
		return cmdStyleShow(args[1:], cio)
	case "set":
		return cmdStyleSet(args[1:], cio)
	case "edit":
		return cmdStyleEdit(args[1:], cio)
	case "check":
		return cmdStyleCheck(args[1:], cio)
	case "diff":
		return cmdStyleDiff(args[1:], cio)
	case "install":
		return cmdStyleInstall(args[1:], cio)
	case "uninstall":
		return cmdStyleUninstall(args[1:], cio)
	default:
		return fmt.Errorf("unknown style subcommand %q\n\n%s", args[0], styleUsageText())
	}
}
