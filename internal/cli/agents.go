package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
)

func agentsUsageText() string {
	return `usage: fleet agents [command] [options]

Discovery & Inspection:
  providers  [--device D] [--json]
  ls         [--device D] [--repo R] [--harness H] [--state S] [--waiting] [--all] [--json]
  inspect    TARGET [--event-limit N] [--json]
  events     TARGET [--kinds K1,K2] [--limit N] [--json]
  artifacts  TARGET [--kind artifact|git_diff|transcript] [--path P] [--final] [--last N] [--max-chars N] [--json]
  note       TARGET [BODY...] [--message TEXT] [--author NAME] [--limit N] [--json]
  paths      [add|rm PATH] [--device D] [--repo R] [--q TEXT] [--json]

Interaction & Lifecycle:
  follow-up  TARGET [MESSAGE...] [--message TEXT] [--stdin] [--mode auto|wake_idle|queue_next|steer] [--from LABEL] [--json]
  handoff    [MESSAGE...] [--session SID] [--message TEXT] [--next-step TEXT] [--status ready|done|blocked|needs_input|progress] [--channel CH] [--topic ID] [--stdin] [--json]
  ask        TARGET [QUESTION...] [--question TEXT] [--stdin] [--timeout S] [--from LABEL] [--json]
  rename     [TARGET] NAME [--session SID] [--json]
  spawn      --harness claude|agy|codex [--backend auto|app|rex|tmux] [--rex] [--tmux]
             [--name NAME] [--device DEV] [--repo PATH]
             [--prompt TEXT | --prompt-file PATH | --stdin] [--policy auto|bypass|safe]
             [--model MODEL] [--strategy least_agents|round_robin]
             [--watch] [--watch-on EVENTS] [--watch-once] [--session SID] [--json]
  close      TARGET [--json]
  close-all  --yes [--harness claude|agy|codex|all] [--device DEV] [--json]

Watching & Routing:
  watch      TARGET [--session SID] [--on idle,waiting,closed] [--once] [--device D] [--pending] [--json]
             TARGET --wait [--on idle,waiting,closed] [--timeout S] [--include-current] [--device D] [--pending] [--json]
             ls [--session SID] [--all] [--json]
             rm ID_OR_TARGET [--session SID] [--json]
  watches    [--target TARGET] [--assistant] [--json]
  unwatch    WATCH_ID_OR_TARGET [--session SID] [--json]
  routing    ls | workspace DEVICE DIR | workspace rm DEVICE | default [--devices D1,D2] [--strategy S] [--policy P]
`
}

func resolveCLICaller(explicitSID string) (sid, harness, cwd string) {
	cwd, _ = os.Getwd()
	sid = strings.TrimSpace(explicitSID)
	if sid == "" {
		sid = strings.TrimSpace(os.Getenv("FLEET_SESSION_ID"))
	}
	if sid == "" {
		if convID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID")); convID != "" {
			sid = convID
			harness = "antigravity"
		}
	}
	if harness == "" && sid != "" {
		parts := strings.SplitN(sid, ":", 3)
		if len(parts) >= 2 && paths.ValidHarness(parts[1]) {
			harness = parts[1]
		}
	}
	if harness == "" {
		switch {
		case os.Getenv("CLAUDECODE") != "":
			harness = "claude"
		case os.Getenv("CODEX_THREAD_ID") != "":
			harness = "codex"
		default:
			harness = "claude"
		}
	}
	return sid, harness, cwd
}

func readOptionalTextSource(flagVal string, posArgs []string, useStdin bool, stdin io.Reader) (string, error) {
	if useStdin {
		if stdin == nil {
			stdin = os.Stdin
		}
		b, err := io.ReadAll(io.LimitReader(stdin, 512*1024))
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	if strings.TrimSpace(flagVal) != "" {
		return flagVal, nil
	}
	if len(posArgs) > 0 {
		return strings.Join(posArgs, " "), nil
	}
	return "", nil
}

func writeCapabilityErrorJSONIfRequested(stdout io.Writer, jsonOut bool, err error) error {
	if !jsonOut || err == nil {
		return err
	}
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && len(apiErr.RawBody) > 0 {
		var obj map[string]any
		if json.Unmarshal(apiErr.RawBody, &obj) == nil && (obj["reason"] != nil || obj["capability"] != nil) {
			_ = writeJSONOut(stdout, obj)
			return err
		}
	}
	return err
}

func cmdAgentsProviders(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents providers", flag.ContinueOnError)
	device := fs.String("device", "", "filter by device name")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents providers [--device D] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.ProvidersResult
	if err := client.Call(api, http.MethodGet, "/v1/providers", nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if filterDev := strings.TrimSpace(*device); filterDev != "" {
		var kept []agents.NodeInfo
		for _, n := range res.Nodes {
			if strings.EqualFold(n.Device, filterDev) {
				kept = append(kept, n)
			}
		}
		res.Nodes = kept
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	if len(res.Nodes) > 0 {
		rows := [][]string{{"DEVICE", "ONLINE", "BACKEND", "SESSIONS", "PROVIDERS"}}
		for _, n := range res.Nodes {
			var pNames []string
			for _, p := range n.Providers {
				tag := p.Provider + ":" + p.Backend
				if !p.Available {
					tag += "(off)"
				}
				pNames = append(pNames, tag)
			}
			rows = append(rows, []string{
				n.Device, fmt.Sprintf("%v", n.Online), cmp.Or(n.DefaultBack, "-"),
				fmt.Sprintf("%d", n.LiveSessions), cmp.Or(strings.Join(pNames, ", "), "-"),
			})
		}
		printTable(cio.Stdout, rows)
		cio.printf("\n")
	} else {
		cio.printf("no connected nodes registered yet\n\n")
	}
	pRows := [][]string{{"PROVIDER", "BACKEND", "IDLE_FOLLOWUP", "QUEUE_BUSY", "STEER", "ASK", "ARCHIVE"}}
	for _, p := range res.Profiles {
		yesNo := func(r agents.CapabilityRule) string {
			if !r.Supported {
				return "no"
			}
			if r.RequiresRuntimeCheck {
				return "probe(" + r.Mechanism + ")"
			}
			return cmp.Or(r.Mechanism, "yes")
		}
		pRows = append(pRows, []string{
			p.Provider, p.Backend,
			yesNo(p.FollowUpIdle), yesNo(p.QueueWhileBusy), yesNo(p.SteerMidTurn),
			yesNo(p.TurnReplyCapture), yesNo(p.ArchiveReconcile),
		})
	}
	printTable(cio.Stdout, pRows)
	return nil
}

func cmdAgentsList(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents ls", flag.ContinueOnError)
	device := fs.String("device", "", "filter by device name")
	repo := fs.String("repo", "", "filter by repo name")
	harness := fs.String("harness", "", "filter by harness (claude|codex|antigravity)")
	state := fs.String("state", "", "filter by state (working|waiting|waiting_permission|waiting_question|waiting_process|idle|closed)")
	waiting := fs.Bool("waiting", false, "shorthand for --state waiting")
	all := fs.Bool("all", false, "include closed/archived sessions")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents ls [--device D] [--repo R] [--harness H] [--state S] [--waiting] [--all] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *device != "" {
		q.Set("device", *device)
	}
	if *repo != "" {
		q.Set("repo", *repo)
	}
	if *harness != "" {
		q.Set("harness", *harness)
	}
	if *waiting {
		q.Set("state", "waiting")
	} else if *state != "" {
		q.Set("state", *state)
	}
	if *all {
		q.Set("include_closed", "true")
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var resp struct {
		Sessions []agents.Session `json:"sessions"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/sessions"+qs, nil, 30*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	if len(resp.Sessions) == 0 {
		cio.printf("no agent sessions\n")
	} else {
		rows := [][]string{{"NAME", "DEVICE", "HARNESS", "BACKEND", "STATE", "REPO", "IDLE_FU", "AGE", "SESSION ID"}}
		for _, s := range resp.Sessions {
			idleFU := "no"
			if s.Capabilities.FollowUpIdle.OK {
				idleFU = cmp.Or(s.Capabilities.FollowUpIdle.Via, "yes")
			}
			rows = append(rows, []string{
				cmp.Or(s.Name, "-"),
				s.Device,
				s.Harness,
				cmp.Or(s.Backend, "-"),
				s.State,
				cmp.Or(s.Repo, "-"),
				idleFU,
				ago(&s.UpdatedAt),
				s.SessionID,
			})
		}
		printTable(cio.Stdout, rows)
	}
	var uResp struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/usage", nil, 5*time.Second, nil, &uResp); err == nil {
		if footer := formatCompactUsageFooter(uResp.Usage); footer != "" {
			cio.printf("\n%s\n", footer)
		}
	}
	return nil
}

func cmdAgentsInspect(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents inspect", flag.ContinueOnError)
	eventLimit := fs.Int("event-limit", 25, "max recent events to show")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents inspect TARGET [--event-limit N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		Session agents.SessionDetail `json:"session"`
	}
	u := "/v1/sessions/" + url.PathEscape(pos[0]) + "?event_limit=" + strconv.Itoa(*eventLimit)
	if err := client.Call(api, http.MethodGet, u, nil, 30*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	s := resp.Session
	cio.printf("Session:     %s (%s)\n", s.SessionID, cmp.Or(s.Name, "-"))
	cio.printf("Provider:    %s · Backend: %s · Device: %s\n", s.Harness, s.Backend, s.Device)
	cio.printf("State:       %s · Repo: %s (%s) · CWD: %s\n", s.State, cmp.Or(s.Repo, "-"), cmp.Or(s.Branch, "-"), cmp.Or(s.CWD, "-"))
	if s.CloseReason != "" {
		cio.printf("CloseReason: %s\n", s.CloseReason)
	}
	cio.printf("Capabilities: idle_follow_up=%v (%s) · queue=%v · steer=%v · ask=%v · artifacts=%v\n",
		s.Capabilities.FollowUpIdle.OK, cmp.Or(s.Capabilities.FollowUpIdle.Reason, s.Capabilities.FollowUpIdle.Via, "-"),
		s.Capabilities.QueueWhileBusy.OK, s.Capabilities.SteerMidTurn.OK,
		s.Capabilities.TurnReply.OK, s.Capabilities.ReadArtifacts.OK,
	)
	if s.LastDigest != nil {
		cio.printf("\nLast Turn (#%d, stop=%s):\n", s.LastDigest.TurnNumber, cmp.Or(s.LastDigest.StopReason, "-"))
		if s.LastDigest.FinalAssistant != "" {
			cio.printf("  %s\n", strings.ReplaceAll(s.LastDigest.FinalAssistant, "\n", "\n  "))
		}
	}
	if len(s.Artifacts) > 0 {
		cio.printf("\nArtifacts (%d):\n", len(s.Artifacts))
		for _, a := range s.Artifacts {
			cio.printf("  [%s] %s (%dB)\n", a.Kind, a.Path, a.SizeBytes)
		}
	}
	if len(s.Events) > 0 {
		cio.printf("\nRecent Events (%d):\n", len(s.Events))
		for _, ev := range s.Events {
			cio.printf("  %s %-16s %s\n", ago(&ev.CreatedAt), ev.Kind, ev.Summary)
		}
	}
	if len(s.Notes) > 0 {
		cio.printf("\nNotes (%d):\n", len(s.Notes))
		for _, n := range s.Notes {
			cio.printf("  %s [%s] %s\n", ago(&n.CreatedAt), n.Author, n.Body)
		}
	}
	return nil
}

func cmdAgentsEvents(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents events", flag.ContinueOnError)
	kinds := fs.String("kinds", "", "comma-separated event kinds filter")
	limit := fs.Int("limit", 50, "maximum events to return")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents events TARGET [--kinds K1,K2] [--limit N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *kinds != "" {
		q.Set("kinds", *kinds)
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var resp struct {
		SessionID string                `json:"session_id"`
		Events    []agents.SessionEvent `json:"events"`
	}
	u := "/v1/sessions/" + url.PathEscape(pos[0]) + "/events?" + q.Encode()
	if err := client.Call(api, http.MethodGet, u, nil, 30*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	if len(resp.Events) == 0 {
		cio.printf("no events for %s\n", resp.SessionID)
		return nil
	}
	for _, ev := range resp.Events {
		cio.printf("%s %-16s %s\n", ago(&ev.CreatedAt), ev.Kind, ev.Summary)
	}
	return nil
}

func cmdAgentsArtifacts(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents artifacts", flag.ContinueOnError)
	kind := fs.String("kind", "", "read kind: artifact|git_diff|transcript")
	pathFlag := fs.String("path", "", "artifact file path when kind=artifact")
	finalOnly := fs.Bool("final", false, "return only final assistant response (for transcript)")
	lastN := fs.Int("last", 0, "last N transcript entries")
	maxChars := fs.Int("max-chars", 0, "max character budget")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents artifacts TARGET [--kind artifact|git_diff|transcript] [--path P] [--final] [--last N] [--max-chars N] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	base := "/v1/sessions/" + url.PathEscape(pos[0])
	if *kind == "" && *pathFlag == "" && !*finalOnly && *lastN == 0 {
		var resp struct {
			SessionID   string                `json:"session_id"`
			GitDiffStat string                `json:"git_diff_stat"`
			Artifacts   []agents.ArtifactInfo `json:"artifacts"`
		}
		if err := client.Call(api, http.MethodGet, base+"/artifacts", nil, 30*time.Second, nil, &resp); err != nil {
			return err
		}
		if *jsonOut {
			return writeJSONOut(cio.Stdout, resp)
		}
		if resp.GitDiffStat != "" {
			cio.printf("Git Diff Stat:\n%s\n\n", resp.GitDiffStat)
		}
		if len(resp.Artifacts) == 0 {
			cio.printf("no indexed artifacts\n")
			return nil
		}
		rows := [][]string{{"KIND", "SIZE", "UPDATED", "PATH"}}
		for _, a := range resp.Artifacts {
			ts := a.UpdatedAt
			rows = append(rows, []string{a.Kind, fmt.Sprintf("%d", a.SizeBytes), ago(&ts), a.Path})
		}
		printTable(cio.Stdout, rows)
		return nil
	}

	q := url.Values{}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	if *pathFlag != "" {
		q.Set("path", *pathFlag)
	}
	if *finalOnly {
		q.Set("final_only", "1")
	}
	if *lastN > 0 {
		q.Set("last_n", strconv.Itoa(*lastN))
	}
	if *maxChars > 0 {
		q.Set("max_chars", strconv.Itoa(*maxChars))
	}
	var readResp agents.NodeReadArtifactResult
	if err := client.Call(api, http.MethodGet, base+"/artifacts/read?"+q.Encode(), nil, 30*time.Second, nil, &readResp); err != nil {
		return writeCapabilityErrorJSONIfRequested(cio.Stdout, *jsonOut, err)
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, readResp)
	}
	cio.printf("%s\n", readResp.Content)
	return nil
}

func cmdAgents(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "help" {
			_, _ = io.WriteString(cio.Stdout, agentsUsageText())
			return nil
		}
		handlers := map[string]func([]string, *IO) error{
			"providers": cmdAgentsProviders,
			"ls":        cmdAgentsList,
			"inspect":   cmdAgentsInspect,
			"events":    cmdAgentsEvents,
			"artifacts": cmdAgentsArtifacts,
			"note":      cmdAgentsNote,
			"follow-up": cmdAgentsFollowUp,
			"handoff":   cmdAgentsHandoff,
			"ask":       cmdAgentsAsk,
			"rename":    cmdAgentsRename,
			"spawn":     cmdAgentsSpawn,
			"close":     cmdAgentsClose,
			"close-all": cmdAgentsCloseAll,
			"watch":     cmdAgentsWatch,
			"watches":   cmdAgentsWatches,
			"unwatch":   cmdAgentsUnwatch,
			"paths":     cmdAgentsPaths,
			"routing":   cmdAgentsRouting,
		}
		if fn, ok := handlers[args[0]]; ok {
			return fn(args[1:], cio)
		}
	}
	return cmdAgentsList(args, cio)
}
