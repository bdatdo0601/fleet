package cli

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func printCuratorStatus(cio *IO, st memory.CuratorStatus) {
	state := "disabled"
	if st.Enabled {
		state = "enabled"
	} else if !st.Configured {
		state = "not configured"
	}
	cio.printf("status:      %s\n", state)
	if st.Configured {
		cio.printf("provider:    %s (%s)\n", st.Provider, st.BaseURL)
		cio.printf("model:       %s\n", st.Model)
		cio.printf("api key:     %s\n", cmp.Or(st.APIKeyHint, "-"))
		if st.Provider == "openrouter" {
			cio.printf("privacy:     data_collection=%s, zdr=%v\n", cmp.Or(st.DataCollection, "deny"), st.ZDR)
		}
		gMode := "auto-apply (opt-out)"
		if st.ReviewGlobal {
			gMode = "review queue (opt-in)"
		}
		cio.printf("global mode: %s\n", gMode)
	}
	cio.printf("queue:       %d pending, %d failed, %d proposal(s) awaiting review\n", st.PendingJobs, st.FailedJobs, st.PendingProposals)
	cio.printf("processed:   %d\n", st.ProcessedCount)
	if st.LastRunAt != "" {
		cio.printf("last run:    %s\n", st.LastRunAt)
	}
	if st.LastError != "" {
		cio.printf("last error:  %s\n", st.LastError)
	}
}

func cmdMemoryCuratorSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory curator setup", flag.ContinueOnError)
	provider := fs.String("provider", "openrouter", "LLM provider (openrouter|openai|ollama|custom)")
	baseURL := fs.String("url", "", "OpenAI-compatible base URL override")
	model := fs.String("model", "", "model slug (default openai/gpt-6-luna for openrouter)")
	opRef := fs.String("op-ref", "", "1Password secret reference (e.g. op://Vault/OpenRouter/credential)")
	apiKeyStdin := fs.Bool("api-key-stdin", false, "read API key from stdin")
	zdr := fs.Bool("zdr", false, "require OpenRouter Zero Data Retention routing")
	reviewGlobal := fs.Bool("review-global", false, "queue global promotions for manual review instead of auto-applying")
	keepAlive := fs.String("keep-alive", "", "Ollama keep_alive duration (e.g. 2m)")
	numCtx := fs.Int("num-ctx", 0, "Ollama context length")
	noTest := fs.Bool("no-test", false, "skip preflight test request before saving")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}

	var apiKey string
	switch {
	case *opRef != "":
		if apiKey, err = cio.readOPRef(*opRef); err != nil {
			return err
		}
	case *apiKeyStdin:
		b, rErr := io.ReadAll(cio.Stdin)
		if rErr != nil {
			return rErr
		}
		apiKey = strings.TrimSpace(string(b))
		if apiKey == "" {
			return fmt.Errorf("empty API key on stdin")
		}
	case *provider == "openrouter" || *provider == "openai":
		var existing memory.CuratorStatus
		_ = client.Call(api, http.MethodGet, "/v1/memory/curator", nil, 10*time.Second, nil, &existing)
		prompt := "API key: "
		if existing.APIKeyHint != "" && existing.Provider == *provider {
			prompt = fmt.Sprintf("API key (Enter to keep %s): ", existing.APIKeyHint)
		}
		if apiKey, err = cio.askSecret(prompt); err != nil {
			return err
		}
	}

	var st memory.CuratorStatus
	if err := client.Call(api, http.MethodPost, "/v1/memory/curator", map[string]any{
		"enabled":       true,
		"provider":      *provider,
		"base_url":      *baseURL,
		"model":         *model,
		"api_key":       apiKey,
		"zdr":           *zdr,
		"review_global": *reviewGlobal,
		"keep_alive":    *keepAlive,
		"num_ctx":       *numCtx,
		"test":          !*noTest,
	}, 45*time.Second, nil, &st); err != nil {
		return err
	}
	printCuratorStatus(cio, st)
	return nil
}

func cmdMemoryCuratorRun(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory curator run", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "max items to curate")
	dryRun := fs.Bool("dry-run", false, "preview decisions without modifying memory.db")
	all := fs.Bool("all", false, "evaluate active preference/feedback entries even if not queued")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory curator run [--limit N] [--dry-run] [--all]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Reports []memory.CurateActionReport `json:"reports"`
		Status  memory.CuratorStatus        `json:"status"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/memory/curator/run", map[string]any{
		"limit":       *limit,
		"dry_run":     *dryRun,
		"include_all": *all,
	}, 120*time.Second, nil, &resp); err != nil {
		return err
	}
	if len(resp.Reports) == 0 {
		cio.printf("nothing to curate\n")
		return nil
	}
	rows := [][]string{{"MEMORY", "ACTION", "TARGET", "APPLIED", "PROPOSAL", "NOTE"}}
	for _, r := range resp.Reports {
		prop := "-"
		if r.QueuedProposalID > 0 {
			prop = fmt.Sprintf("#%d", r.QueuedProposalID)
		}
		target := "-"
		if r.TargetScope != "" || r.TargetKey != "" {
			target = r.TargetScope + "/" + r.TargetKey
		}
		rows = append(rows, []string{
			r.MemoryScope + "/" + r.MemoryKey, r.Action, target,
			strconv.FormatBool(r.Applied), prop, memory.TruncateRunes(cmp.Or(r.Error, r.Reason), 48),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func runMemoryWorkerSubcommand[S any](
	kind, actionName, endpoint string,
	args []string,
	cio *IO,
	setupFn, actionFn func([]string, *IO) error,
	printFn func(*IO, S),
) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet memory %s setup|status|%s|disable", kind, actionName)
	}
	switch args[0] {
	case "setup":
		return setupFn(args[1:], cio)
	case actionName:
		return actionFn(args[1:], cio)
	case "status":
		if err := parseFlagsNoPositional("memory "+kind+" status", args[1:]); err != nil {
			return err
		}
		api, err := client.ResolveAPI("")
		if err != nil {
			return err
		}
		var st S
		if err := client.Call(api, http.MethodGet, endpoint, nil, 15*time.Second, nil, &st); err != nil {
			return err
		}
		printFn(cio, st)
		return nil
	case "disable":
		if err := parseFlagsNoPositional("memory "+kind+" disable", args[1:]); err != nil {
			return err
		}
		api, err := client.ResolveAPI("")
		if err != nil {
			return err
		}
		var st S
		if err := client.Call(api, http.MethodPost, endpoint, map[string]any{"disable": true}, 15*time.Second, nil, &st); err != nil {
			return err
		}
		printFn(cio, st)
		return nil
	default:
		return fmt.Errorf("unknown %s subcommand %q", kind, args[0])
	}
}

func cmdMemoryCurator(args []string, cio *IO) error {
	return runMemoryWorkerSubcommand("curator", "run", "/v1/memory/curator", args, cio, cmdMemoryCuratorSetup, cmdMemoryCuratorRun, printCuratorStatus)
}
