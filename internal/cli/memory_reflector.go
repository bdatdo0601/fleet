package cli

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func printReflectorStatus(cio *IO, st memory.ReflectorStatus) {
	state := "disabled"
	if st.Enabled {
		state = "enabled"
	} else if !st.Configured {
		state = "not configured"
	}
	cio.printf("status:        %s\n", state)
	if st.Configured {
		cio.printf("provider:      %s (%s)\n", st.Provider, st.BaseURL)
		cio.printf("model:         %s\n", st.Model)
		if st.ObserverModel != "" {
			cio.printf("observer:      %s\n", st.ObserverModel)
		}
		cio.printf("api key:       %s\n", cmp.Or(st.APIKeyHint, "-"))
		if st.Provider == "openrouter" {
			cio.printf("privacy:       data_collection=%s, zdr=%v\n", cmp.Or(st.DataCollection, "deny"), st.ZDR)
		}
		cio.printf("threshold:     %d tokens\n", st.ReflectTokenThreshold)
	}
	cio.printf("observations:  %d unreflected (~%d tokens)\n", st.UnreflectedObservations, st.UnreflectedTokens)
	cio.printf("jobs:          %d pending, %d failed\n", st.PendingJobs, st.FailedJobs)
	cio.printf("processed:     %d\n", st.ProcessedCount)
	if st.LastRunAt != "" {
		cio.printf("last reflect:  %s\n", st.LastRunAt)
	}
	if st.LastDecayAt != "" {
		cio.printf("last decay:    %s\n", st.LastDecayAt)
	}
	if st.LastError != "" {
		cio.printf("last error:    %s\n", st.LastError)
	}
}

func cmdMemoryReflectorSetup(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory reflector setup", flag.ContinueOnError)
	provider := fs.String("provider", "openrouter", "LLM provider (openrouter|openai|ollama|custom)")
	baseURL := fs.String("url", "", "OpenAI-compatible base URL override")
	model := fs.String("model", "", "reflector model slug")
	observerModel := fs.String("observer-model", "", "optional faster model for Observer compression")
	opRef := fs.String("op-ref", "", "1Password secret reference")
	apiKeyStdin := fs.Bool("api-key-stdin", false, "read API key from stdin")
	zdr := fs.Bool("zdr", false, "require OpenRouter Zero Data Retention routing")
	keepAlive := fs.String("keep-alive", "", "Ollama keep_alive duration")
	numCtx := fs.Int("num-ctx", 0, "Ollama context length")
	threshold := fs.Int("threshold", memory.DefaultReflectTokenThreshold, "unreflected token threshold")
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
		var existing memory.ReflectorStatus
		_ = client.Call(api, http.MethodGet, "/v1/memory/reflector", nil, 10*time.Second, nil, &existing)
		prompt := "API key: "
		if existing.APIKeyHint != "" && existing.Provider == *provider {
			prompt = fmt.Sprintf("API key (Enter to keep %s): ", existing.APIKeyHint)
		}
		if apiKey, err = cio.askSecret(prompt); err != nil {
			return err
		}
	}

	var st memory.ReflectorStatus
	if err := client.Call(api, http.MethodPost, "/v1/memory/reflector", map[string]any{
		"enabled":                 true,
		"provider":                *provider,
		"base_url":                *baseURL,
		"model":                   *model,
		"observer_model":          *observerModel,
		"api_key":                 apiKey,
		"zdr":                     *zdr,
		"keep_alive":              *keepAlive,
		"num_ctx":                 *numCtx,
		"reflect_token_threshold": *threshold,
		"test":                    !*noTest,
	}, 45*time.Second, nil, &st); err != nil {
		return err
	}
	printReflectorStatus(cio, st)
	return nil
}

func cmdMemoryReflect(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory reflect", flag.ContinueOnError)
	scope := fs.String("scope", "", "optional scope filter")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory reflect [--scope S]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Reports []memory.ReflectReport `json:"reports"`
		Status  memory.ReflectorStatus `json:"status"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/memory/reflect", map[string]any{
		"scope": *scope, "force": true,
	}, 120*time.Second, nil, &resp); err != nil {
		return err
	}
	if len(resp.Reports) == 0 {
		cio.printf("no unreflected observations\n")
		return nil
	}
	rows := [][]string{{"SCOPE", "OBS", "CREATED", "UPDATED", "CONFLICTS", "NOTE"}}
	for _, r := range resp.Reports {
		rows = append(rows, []string{
			r.Scope, strconv.Itoa(r.ObservationsRead), strconv.Itoa(r.NodesCreated),
			strconv.Itoa(r.NodesUpdated), strconv.Itoa(r.ContradictionsFound), memory.TruncateRunes(r.Error, 48),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdMemoryObserve(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory observe", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "max sessions to scan")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet memory observe [--limit N]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Observed int `json:"observed"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/memory/observe", map[string]any{"limit": *limit}, 60*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("recorded %d new coding-session observation(s)\n", resp.Observed)
	return nil
}

func cmdMemoryDecay(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("memory decay", args); err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var rep memory.DecayReport
	if err := client.Call(api, http.MethodPost, "/v1/memory/decay", nil, 30*time.Second, nil, &rep); err != nil {
		return err
	}
	cio.printf("decay sweep: evaluated=%d dormant=%d archived=%d reactivated=%d pinned_skipped=%d\n",
		rep.Evaluated, rep.DemotedDormant, rep.Archived, rep.Reactivated, rep.SkippedPinned)
	return nil
}

func cmdMemoryLink(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory link", flag.ContinueOnError)
	reason := fs.String("reason", "", "optional edge reason")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 3 {
		return fmt.Errorf("usage: fleet memory link SRC_SCOPE/KEY REL DST_SCOPE/KEY [--reason R]")
	}
	ss, sk, err := parseMemoryTarget(pos[0], "")
	if err != nil {
		return err
	}
	ds, dk, err := parseMemoryTarget(pos[2], "")
	if err != nil {
		return err
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Edge memory.EdgeView `json:"edge"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/memory/edges", map[string]any{
		"src_scope": ss, "src_key": sk, "rel": pos[1], "dst_scope": ds, "dst_key": dk, "reason": *reason,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("linked %s/%s -[%s]-> %s/%s (edge #%d)\n", ss, sk, resp.Edge.Rel, ds, dk, resp.Edge.ID)
	return nil
}

func cmdMemoryFeedback(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory feedback", flag.ContinueOnError)
	scopeFlag := fs.String("scope", "", "memory scope")
	note := fs.String("note", "", "optional feedback note")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return fmt.Errorf("usage: fleet memory feedback TARGET helpful|corrected [--scope S] [--note N]")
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
	if err := client.Call(api, http.MethodPost, "/v1/memory/feedback", map[string]any{
		"scope": scope, "key": key, "mode": "manual", "outcome": pos[1], "note": *note,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("%s/%s: strength=%.2f stability=%.0fd activation=%.2f status=%s\n",
		resp.Memory.Scope, resp.Memory.Key, resp.Memory.Strength, resp.Memory.StabilityDays, resp.Memory.Activation, resp.Memory.Status)
	return nil
}

func cmdMemoryGraph(args []string, cio *IO) error {
	fs := flag.NewFlagSet("memory graph", flag.ContinueOnError)
	scope := fs.String("scope", "", "scope filter")
	kind := fs.String("kind", "", "kind filter")
	rel := fs.String("rel", "", "edge relation filter")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *scope != "" {
		q.Set("scope", *scope)
	}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	if *rel != "" {
		q.Set("rel", *rel)
	}
	if len(pos) == 1 {
		cs, ck, pErr := parseMemoryTarget(pos[0], *scope)
		if pErr != nil {
			return pErr
		}
		q.Set("center_scope", cs)
		q.Set("center_key", ck)
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var sub memory.SubgraphResult
	if err := client.Call(api, http.MethodGet, "/v1/memory/graph"+qs, nil, 15*time.Second, nil, &sub); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, sub)
	}
	cio.printf("nodes: %d, edges: %d, pinned contradictions: %d\n", len(sub.Nodes), len(sub.Edges), len(sub.Contradictions))
	for _, e := range sub.Edges {
		cio.printf("  %s/%s -[%s]-> %s/%s\n", e.SrcScope, e.SrcKey, e.Rel, e.DstScope, e.DstKey)
	}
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

func cmdMemoryReflector(args []string, cio *IO) error {
	return runMemoryWorkerSubcommand("reflector", "run", "/v1/memory/reflector", args, cio, cmdMemoryReflectorSetup, cmdMemoryReflect, printReflectorStatus)
}
