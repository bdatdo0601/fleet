package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func memoryUsageText() string {
	return `usage: fleet memory <subcommand> [options]

Subcommands:
  ls        [--scope S] [--kind K] [--pinned] [--session SID] [--all] [--limit N] [--json]
  search    QUERY [--scope S] [--kind K] [--pinned] [--session SID] [--limit N] [--json]
  get       TARGET [--scope S] [--history] [--json]
  set       TARGET [BODY] [--scope S] [--kind K] [--summary S] [--pinned] [--source human|fleet] [--harness H] [--session SID] [--file PATH] [--stdin] [--json]
  edit      TARGET [--scope S] [--kind K] [--summary S] [--pinned]
  rm        TARGET [--scope S] [--session SID] [--hard] [--json]
  link      SRC_SCOPE/KEY REL DST_SCOPE/KEY [--reason R]
  feedback  TARGET helpful|corrected [--scope S] [--note N]
  graph     [CENTER_SCOPE/KEY] [--scope S] [--kind K] [--rel R] [--json]
  history   [TARGET] [--scope S] [--limit N]
  revert    TARGET --rev N [--scope S]
  context   [--repo R] [--device D]
  import    [--dry-run] [--force]
  observe   [--limit N]
  reflect   [--scope S]
  decay
  reflector setup|status|run|disable
  embed     setup|status|backfill|disable
`
}

func resolveMemoryRepoSlug(api, sessionID string) string {
	if sid := strings.TrimSpace(sessionID); sid != "" && api != "" {
		var resp struct {
			Session agents.SessionDetail `json:"session"`
		}
		if err := client.Call(api, http.MethodGet, "/v1/sessions/"+url.PathEscape(sid), nil, 10*time.Second, nil, &resp); err == nil {
			if resp.Session.CWD != "" {
				if fi, err := os.Stat(resp.Session.CWD); err == nil && fi.IsDir() {
					if repo := memory.CanonicalRepo(resp.Session.CWD); repo != "" {
						return repo
					}
				}
			}
			if repo := memory.NormalizeSlug(resp.Session.Repo, 80); repo != "" {
				return repo
			}
			if resp.Session.CWD != "" {
				if repo := memory.CanonicalRepo(resp.Session.CWD); repo != "" {
					return repo
				}
			}
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		return memory.CanonicalRepo(cwd)
	}
	return ""
}

func defaultMemoryRepoScope(api, sessionID string) string {
	if repo := resolveMemoryRepoSlug(api, sessionID); repo != "" {
		return "repo:" + repo
	}
	return "global"
}

func parseMemoryTarget(target, explicitScope string) (string, string, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "", "", fmt.Errorf("memory target is required")
	}
	if explicitScope == "" {
		if scopePart, keyPart, ok := strings.Cut(t, "/"); ok && scopePart != "" && keyPart != "" {
			return scopePart, keyPart, nil
		}
		return "global", t, nil
	}
	return explicitScope, t, nil
}

func printMemoriesTable(cio *IO, items []memory.Item) {
	if len(items) == 0 {
		cio.printf("no memories found\n")
		return
	}
	rows := [][]string{{"SCOPE", "KEY", "KIND", "ACT", "STATUS", "UPDATED", "SUMMARY"}}
	for _, it := range items {
		up := it.UpdatedAt
		act := fmt.Sprintf("%.0f%%", it.Activation*100)
		if it.Pinned {
			act = "pin"
		}
		rows = append(rows, []string{
			it.Scope, it.Key, it.Kind, act, it.Status, ago(&up), memory.TruncateRunes(it.Summary, 64),
		})
	}
	printTable(cio.Stdout, rows)
}

func cmdMemoryLS(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory ls", flag.ContinueOnError)
	scope := fs.String("scope", "", "scope filter (current, global, repo:<name>, device:<name>, wiki:agent, all)")
	kind := fs.String("kind", "", "kind filter")
	pinned := fs.Bool("pinned", false, "only pinned entries")
	sessionFlag := fs.String("session", "", "caller session_id (for --scope current)")
	all := fs.Bool("all", false, "include dormant, archived, and superseded entries")
	limit := fs.Int("limit", 30, "max entries")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory ls [--scope S] [--kind K] [--pinned] [--session SID] [--all] [--limit N] [--json]")
	}
	return fetchAndPrintMemories(cio, "", *scope, *kind, *pinned, *sessionFlag, *all, *limit, *jsonOut)
}

func cmdMemorySearch(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory search", flag.ContinueOnError)
	scope := fs.String("scope", "", "scope filter (current, global, repo:<name>, device:<name>, wiki:agent, all)")
	kind := fs.String("kind", "", "kind filter")
	pinned := fs.Bool("pinned", false, "only pinned entries")
	sessionFlag := fs.String("session", "", "caller session_id (for --scope current)")
	all := fs.Bool("all", false, "include archived entries")
	limit := fs.Int("limit", 20, "max entries")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("usage: fleet memory search QUERY [--scope S] [--kind K] [--pinned] [--session SID] [--limit N] [--json]")
	}
	return fetchAndPrintMemories(cio, strings.Join(pos, " "), *scope, *kind, *pinned, *sessionFlag, *all, *limit, *jsonOut)
}

func fetchAndPrintMemories(cio *IO, query, scope, kind string, pinned bool, sessionID string, includeAll bool, limit int, jsonOut bool) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	switch strings.TrimSpace(scope) {
	case "":
	case "current":
		if repo := resolveMemoryRepoSlug(api, sessionID); repo != "" {
			q.Set("scopes", "global,repo:"+repo)
		} else {
			q.Set("scope", "global")
		}
	case "all":
	default:
		q.Set("scope", strings.TrimSpace(scope))
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	if pinned {
		q.Set("pinned", "true")
	}
	if includeAll {
		q.Set("include_archived", "true")
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var resp struct {
		Memories []memory.Item `json:"memories"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/memory"+qs, nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	printMemoriesTable(cio, resp.Memories)
	return nil
}

func cmdMemoryGet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory get", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	histFlag := fs.Bool("history", false, "show revision history")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet memory get TARGET [--scope S] [--history] [--json]")
	}
	scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{"scope": {scope}, "key": {key}}
	if *histFlag {
		q.Set("history", "true")
	}
	var detail memory.ItemDetail
	if err := client.Call(api, http.MethodGet, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second, nil, &detail); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, detail)
	}
	it := detail.Item
	cio.printf("scope:      %s\nkey:        %s\nkind:       %s\nstatus:     %s (pinned=%v, activation=%.0f%%, stability=%.0fd)\nsource:     %s (rev %d)\nupdated:    %s (%s)\nsummary:    %s\n\n%s\n",
		it.Scope, it.Key, it.Kind, it.Status, it.Pinned, it.Activation*100, it.StabilityDays, it.Source, it.Revision,
		it.UpdatedAt, cmp.Or(it.Device, "-"), it.Summary, it.Body)
	if len(detail.Edges) > 0 {
		cio.printf("\nLinks:\n")
		for _, e := range detail.Edges {
			arrow := "->"
			if e.Direction == "in" {
				arrow = "<-"
			}
			cio.printf("  %s [%s] %s/%s (%s)\n", arrow, e.Rel, e.NeighborScope, e.NeighborKey, e.NeighborKind)
		}
	}
	if len(detail.History) > 0 {
		cio.printf("\nHistory:\n")
		for _, r := range detail.History {
			cio.printf("  r%d  %s  %-7s  %-10s  %s\n", r.Revision, r.CreatedAt, r.Status, r.Source, r.Reason)
		}
	}
	return nil
}

func readBodyInput(pos []string, filePath string, fromStdin bool, cio *IO) (string, error) {
	if filePath != "" {
		b, err := os.ReadFile(filePath)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if len(pos) > 0 {
		return strings.Join(pos, " "), nil
	}
	if fromStdin {
		b, err := io.ReadAll(cio.Stdin)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if f, ok := cio.Stdin.(*os.File); !ok || !isTerminalFile(f) {
		if cio.Stdin != nil {
			b, err := io.ReadAll(cio.Stdin)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(string(b)) != "" {
				return string(b), nil
			}
		}
	}
	return "", fmt.Errorf("body is required (pass inline, --file PATH, or --stdin)")
}

func isTerminalFile(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func cmdMemorySet(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory set", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "target scope (default global, or current repo with --session/--source fleet)")
	kind := fs.String("kind", "preference", "kind (preference|constraint|decision|procedure|project|commitment|person)")
	summary := fs.String("summary", "", "concise 1-line summary")
	sourceFlag := fs.String("source", "human", "memory source (human|fleet)")
	harnessFlag := fs.String("harness", "", "optional harness name")
	sessionFlag := fs.String("session", "", "caller session_id (resolves default repo scope)")
	pinned := fs.Bool("pinned", false, "pin into stable prefix and exempt from decay")
	filePath := fs.String("file", "", "read body from file")
	fromStdin := fs.Bool("stdin", false, "read body from stdin")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("usage: fleet memory set TARGET [BODY] [--scope S] [--kind K] [--summary S] [--pinned] [--source human|fleet] [--session SID] [--file PATH] [--stdin] [--json]")
	}
	body, err := readBodyInput(pos[1:], *filePath, *fromStdin, cio)
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
	if err != nil {
		return err
	}
	if *scopeFlag == "" && !strings.Contains(pos[0], "/") && (*sessionFlag != "" || *sourceFlag == "fleet") {
		scope = defaultMemoryRepoScope(api, *sessionFlag)
	}
	source := cmp.Or(strings.TrimSpace(*sourceFlag), "human")
	reason := "cli_set"
	if source == "fleet" {
		reason = "agent_set"
	}
	payload := map[string]any{
		"scope":   scope,
		"key":     key,
		"kind":    *kind,
		"summary": *summary,
		"body":    body,
		"source":  source,
		"reason":  reason,
	}
	if *harnessFlag != "" {
		payload["harness"] = *harnessFlag
	}
	if *sessionFlag != "" {
		payload["session_id"] = *sessionFlag
	}
	if *pinned {
		payload["pinned"] = true
	}
	var res memory.UpsertResult
	if err := client.Call(api, http.MethodPost, "/v1/memory", payload, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("%s %s/%s (kind=%s pinned=%v rev=%d)\n", res.Action, res.Item.Scope, res.Item.Key, res.Item.Kind, res.Item.Pinned, res.Item.Revision)
	return nil
}

func cmdMemoryEdit(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory edit", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	kindFlag := fs.String("kind", "", "override kind")
	summaryFlag := fs.String("summary", "", "override summary")
	pinned := fs.Bool("pinned", false, "pin entry")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet memory edit TARGET [--scope S] [--kind K] [--summary S] [--pinned]")
	}
	scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{"scope": {scope}, "key": {key}}
	var detail memory.ItemDetail
	var existingBody, curKind, curSummary string
	err = client.Call(api, http.MethodGet, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second, nil, &detail)
	if err == nil {
		existingBody, curKind, curSummary = detail.Item.Body, detail.Item.Kind, detail.Item.Summary
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
			return err
		}
	}

	tmp, err := os.CreateTemp("", "fleet-memory-*.md")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.WriteString(existingBody); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Close()

	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi")
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		parts = []string{"vi"}
	}
	cmd := exec.Command(parts[0], append(parts[1:], tmpPath)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = cio.Stdin, cio.Stdout, cio.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor failed: %w", err)
	}
	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"scope":   scope,
		"key":     key,
		"kind":    cmp.Or(*kindFlag, curKind, "preference"),
		"summary": cmp.Or(*summaryFlag, curSummary),
		"body":    string(edited),
		"source":  "human",
		"reason":  "cli_edit",
	}
	if *pinned {
		payload["pinned"] = true
	}
	var res memory.UpsertResult
	if err := client.Call(api, http.MethodPost, "/v1/memory", payload, 15*time.Second, nil, &res); err != nil {
		return err
	}
	cio.printf("%s %s/%s (rev=%d)\n", res.Action, res.Item.Scope, res.Item.Key, res.Item.Revision)
	return nil
}

func cmdMemoryRM(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory rm", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	sessionFlag := fs.String("session", "", "caller session_id (resolves default repo scope)")
	hard := fs.Bool("hard", false, "permanently delete row (keeps audit revisions)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet memory rm TARGET [--scope S] [--session SID] [--hard] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
	if err != nil {
		return err
	}
	if *scopeFlag == "" && !strings.Contains(pos[0], "/") && *sessionFlag != "" {
		scope = defaultMemoryRepoScope(api, *sessionFlag)
	}
	q := url.Values{"scope": {scope}, "key": {key}}
	if *hard {
		q.Set("hard", "true")
	}
	if *sessionFlag != "" {
		q.Set("session_id", *sessionFlag)
	}
	if err := client.Call(api, http.MethodDelete, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second, nil, nil); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, map[string]any{"removed": true, "scope": scope, "key": key})
	}
	cio.printf("removed %s/%s\n", scope, key)
	return nil
}

func cmdMemoryHistory(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory history", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	limit := fs.Int("limit", 30, "max revisions")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: fleet memory history [TARGET] [--scope S] [--limit N]")
	}
	q := url.Values{}
	if len(pos) == 1 {
		scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
		if err != nil {
			return err
		}
		q.Set("scope", scope)
		q.Set("key", key)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var resp struct {
		Revisions []memory.Revision `json:"revisions"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/memory/history"+qs, nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if len(resp.Revisions) == 0 {
		cio.printf("no revisions found\n")
		return nil
	}
	rows := [][]string{{"TARGET", "REV", "STATUS", "SOURCE", "DEVICE", "WHEN", "REASON"}}
	for _, r := range resp.Revisions {
		cr := r.CreatedAt
		rows = append(rows, []string{
			r.Scope + "/" + r.Key, fmt.Sprintf("r%d", r.Revision), r.Status, r.Source,
			cmp.Or(r.Device, "-"), ago(&cr), r.Reason,
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdMemoryRevert(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory revert", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	rev := fs.Int("rev", 0, "revision number to restore")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *rev <= 0 {
		return fmt.Errorf("usage: fleet memory revert TARGET --rev N [--scope S]")
	}
	scope, key, err := parseMemoryTarget(pos[0], *scopeFlag)
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Memory memory.Item `json:"memory"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/memory/revert", map[string]any{
		"scope": scope, "key": key, "revision": *rev,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("reverted %s/%s -> rev %d\n", resp.Memory.Scope, resp.Memory.Key, resp.Memory.Revision)
	return nil
}

func cmdMemoryContext(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory context", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "repo slug (defaults to current git repo)")
	devFlag := fs.String("device", "", "device name")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory context [--repo R] [--device D]")
	}
	repo := *repoFlag
	if repo == "" {
		if cwd, cErr := os.Getwd(); cErr == nil {
			repo = memory.CanonicalRepo(cwd)
		}
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if repo != "" {
		q.Set("repo", repo)
	}
	if *devFlag != "" {
		q.Set("device", *devFlag)
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var res memory.ContextResult
	if err := client.Call(api, http.MethodGet, "/v1/memory/context"+qs, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	cio.printf("%s\n", res.Rendered)
	return nil
}

func cmdMemoryImport(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory import", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview files without uploading")
	force := fs.Bool("force", false, "re-upload even if already cached")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory import [--dry-run] [--force]")
	}
	rep, err := memory.HarvestLocal(memory.HarvestOpts{
		DryRun: *dryRun,
		Force:  *force,
	})
	if err != nil {
		return err
	}
	if *dryRun {
		cio.printf("scanned %d file(s): %d pending, %d already synced\n", rep.Scanned, rep.Pending, rep.Skipped)
		for _, it := range rep.Items {
			cio.printf("  %s/%s (%s) <- %s\n", it.Scope, it.Key, it.Kind, it.OriginPath)
		}
		return nil
	}
	cio.printf("scanned %d file(s): +%d created, ~%d updated, %d unchanged, %d stale (skipped %d cached)\n",
		rep.Scanned, rep.Created, rep.Updated, rep.Unchanged, rep.Stale, rep.Skipped)
	return nil
}

var memorySubcommands = map[string]func([]string, *IO) error{
	"ls":        cmdMemoryLS,
	"search":    cmdMemorySearch,
	"get":       cmdMemoryGet,
	"set":       cmdMemorySet,
	"edit":      cmdMemoryEdit,
	"rm":        cmdMemoryRM,
	"link":      cmdMemoryLink,
	"feedback":  cmdMemoryFeedback,
	"graph":     cmdMemoryGraph,
	"history":   cmdMemoryHistory,
	"revert":    cmdMemoryRevert,
	"context":   cmdMemoryContext,
	"import":    cmdMemoryImport,
	"observe":   cmdMemoryObserve,
	"reflect":   cmdMemoryReflect,
	"decay":     cmdMemoryDecay,
	"reflector": cmdMemoryReflector,
	"embed":     cmdMemoryEmbed,
}

func cmdMemory(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(cio.Stdout, memoryUsageText())
		return nil
	}
	sub, rest := args[0], args[1:]
	fn, ok := memorySubcommands[sub]
	if !ok {
		return fmt.Errorf("unknown memory subcommand %q\n\n%s", sub, memoryUsageText())
	}
	return fn(rest, cio)
}
