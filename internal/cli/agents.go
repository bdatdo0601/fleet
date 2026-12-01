package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/session"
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

func cmdAgentsNote(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents note", flag.ContinueOnError)
	msg := fs.String("message", "", "note text to append")
	author := fs.String("author", "", "note author")
	limit := fs.Int("limit", 50, "max notes when listing")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: fleet agents note TARGET [BODY...] [--message TEXT] [--author NAME] [--limit N] [--json]")
	}
	target := pos[0]
	body := cmp.Or(strings.TrimSpace(*msg), strings.TrimSpace(strings.Join(pos[1:], " ")))
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	path := "/v1/sessions/" + url.PathEscape(target) + "/notes"
	if body == "" {
		var resp struct {
			SessionID string               `json:"session_id"`
			Notes     []agents.SessionNote `json:"notes"`
		}
		if err := client.Call(api, http.MethodGet, path+"?limit="+strconv.Itoa(*limit), nil, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		if *jsonOut {
			return writeJSONOut(cio.Stdout, resp)
		}
		if len(resp.Notes) == 0 {
			cio.printf("no notes\n")
			return nil
		}
		for _, n := range resp.Notes {
			cio.printf("%s [%s] %s\n", ago(&n.CreatedAt), n.Author, n.Body)
		}
		return nil
	}
	var addResp struct {
		Note agents.SessionNote `json:"note"`
	}
	if err := client.Call(api, http.MethodPost, path, map[string]string{
		"author": *author,
		"body":   body,
	}, 15*time.Second, nil, &addResp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, addResp)
	}
	cio.printf("noted #%d on %s\n", addResp.Note.ID, addResp.Note.SessionID)
	return nil
}

func cmdAgentsFollowUp(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents follow-up", flag.ContinueOnError)
	msg := fs.String("message", "", "follow-up message")
	useStdin := fs.Bool("stdin", false, "read message from stdin")
	mode := fs.String("mode", "auto", "delivery mode (auto|wake_idle|queue_next|steer)")
	from := fs.String("from", "", "sender label")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: fleet agents follow-up TARGET [MESSAGE...] [--message TEXT] [--stdin] [--mode auto|wake_idle|queue_next|steer] [--json]")
	}
	text, err := readOptionalTextSource(*msg, pos[1:], *useStdin, cio.Stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("follow-up message is required")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	fromLabel := strings.TrimSpace(*from)
	if fromLabel == "" {
		if _, ok := agents.ParseAssistantTarget(pos[0]); ok {
			if sid, _, _ := resolveCLICaller(""); sid != "" {
				fromLabel = sid
			}
		}
	}
	var res core.FollowUpResult
	err = client.Call(api, http.MethodPost, "/v1/sessions/"+url.PathEscape(pos[0])+"/follow-up", map[string]string{
		"message": text,
		"mode":    *mode,
		"from":    fromLabel,
	}, 30*time.Second, nil, &res)
	if err != nil {
		return writeCapabilityErrorJSONIfRequested(cio.Stdout, *jsonOut, err)
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("delivered to %s (%s) via=%s mode=%s\n", res.SessionID, res.Device, res.Via, res.Mode)
	return nil
}

func cmdAgentsHandoff(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents handoff", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "source session ID (auto-detected if omitted)")
	msg := fs.String("message", "", "handoff summary message")
	nextStep := fs.String("next-step", "", "requested next step for the assistant")
	status := fs.String("status", "ready", "handoff status (ready|done|blocked|needs_input|progress)")
	channel := fs.String("channel", "", "override assistant target channel")
	topic := fs.String("topic", "", "override assistant target topic ID")
	useStdin := fs.Bool("stdin", false, "read handoff message from stdin")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	text, err := readOptionalTextSource(*msg, pos, *useStdin, cio.Stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("usage: fleet agents handoff [MESSAGE...] [--session SID] [--message TEXT] [--next-step TEXT] [--status ready|done|blocked|needs_input|progress] [--channel CH] [--topic ID] [--stdin] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	sid, harness, cwd := resolveCLICaller(*sessionFlag)
	endpoint := "/v1/sessions/handoff"
	body := map[string]any{
		"message":   text,
		"next_step": strings.TrimSpace(*nextStep),
		"status":    strings.TrimSpace(*status),
		"channel":   strings.TrimSpace(*channel),
		"topic_id":  strings.TrimSpace(*topic),
	}
	if sid != "" {
		endpoint = "/v1/sessions/" + url.PathEscape(sid) + "/handoff"
	} else {
		body["harness"] = harness
		body["cwd"] = cwd
	}
	var res core.HandoffResult
	if err := client.Call(api, http.MethodPost, endpoint, body, 30*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	topicPart := ""
	if res.TopicID != "" {
		topicPart = " topic=" + res.TopicID
	}
	cio.printf("handed off %s -> #%s (%s%s)\n", res.SessionID, res.ChannelID, res.Status, topicPart)
	return nil
}

func cmdAgentsAsk(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents ask", flag.ContinueOnError)
	question := fs.String("question", "", "question text")
	useStdin := fs.Bool("stdin", false, "read question from stdin")
	timeoutSec := fs.Float64("timeout", 30.0, "max wait seconds")
	from := fs.String("from", "", "sender label")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: fleet agents ask TARGET [QUESTION...] [--question TEXT] [--stdin] [--timeout S] [--json]")
	}
	qText, err := readOptionalTextSource(*question, pos[1:], *useStdin, cio.Stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(qText) == "" {
		return fmt.Errorf("question text is required")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	httpTimeout := time.Duration(max(min(*timeoutSec, 120.0)+10.0, 10.0) * float64(time.Second))
	var res core.AskAgentResult
	err = client.Call(api, http.MethodPost, "/v1/sessions/"+url.PathEscape(pos[0])+"/ask", map[string]any{
		"question": qText,
		"timeout":  *timeoutSec,
		"from":     *from,
	}, httpTimeout, nil, &res)
	if err != nil {
		return writeCapabilityErrorJSONIfRequested(cio.Stdout, *jsonOut, err)
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	if res.TimedOut {
		cio.printf("timed out waiting for %s (state=%s)\n", res.SessionID, res.State)
		return nil
	}
	cio.printf("%s\n", res.Answer)
	return nil
}

func cmdAgentsRename(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents rename", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "target session ID")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	var target, name string
	switch len(pos) {
	case 1:
		sid, _, _ := resolveCLICaller(*sessionFlag)
		if sid == "" {
			return fmt.Errorf("usage: fleet agents rename [TARGET] NAME [--session SID] [--json]")
		}
		target = sid
		name = pos[0]
	case 2:
		target = pos[0]
		name = pos[1]
	default:
		return fmt.Errorf("usage: fleet agents rename [TARGET] NAME [--session SID] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res map[string]string
	if err := client.Call(api, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/rename", map[string]string{
		"name": name,
	}, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("renamed %s -> %s\n", res["session_id"], res["name"])
	return nil
}

type spawnWatchOpts struct {
	Enabled    bool
	SessionSID string
	Events     []string
	Once       bool
}

func registerAgentWatch(api, callerSID, target, targetDev, targetName string, events []string, once, allowPending bool) (*agents.Watch, error) {
	sid, harness, cwd := resolveCLICaller(callerSID)
	body := map[string]any{
		"harness":       harness,
		"cwd":           cwd,
		"target":        target,
		"target_device": targetDev,
		"target_name":   targetName,
		"events":        events,
		"once":          once,
		"allow_pending": allowPending,
	}
	if sid != "" {
		body["session_id"] = sid
	}
	var resp struct {
		Watch agents.Watch `json:"watch"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/sessions/watches", body, 15*time.Second, nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Watch, nil
}

func readSpawnPrompt(cio *IO, promptFlag, promptFile string, useStdin bool) (string, error) {
	if promptFile != "" {
		b, err := os.ReadFile(promptFile)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if useStdin {
		stdinR := cio.Stdin
		if stdinR == nil {
			stdinR = os.Stdin
		}
		b, err := io.ReadAll(io.LimitReader(stdinR, 512*1024))
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return promptFlag, nil
}

func printSpawnResult(cio *IO, jsonOut bool, res core.SpawnAgentResult, watch *agents.Watch) error {
	if jsonOut {
		if watch != nil {
			return writeJSONOut(cio.Stdout, map[string]any{
				"session_id":    res.SessionID,
				"target_device": res.TargetDevice,
				"harness":       res.Harness,
				"backend":       res.Backend,
				"session_name":  res.SessionName,
				"repo_path":     res.RepoPath,
				"raw_id":        res.RawID,
				"status":        res.Status,
				"worker_online": res.WorkerOnline,
				"session":       res.Session,
				"watch":         watch,
			})
		}
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("spawned %s (harness=%s backend=%s device=%s repo=%s)\n",
		cmp.Or(res.SessionID, res.SessionName), res.Harness, res.Backend, res.TargetDevice, res.RepoPath)
	if watch != nil {
		cio.printf("watching %s -> %s (id=%s)\n", watch.TargetName, watch.WatcherSession, watch.ID)
	}
	return nil
}

func cmdAgentsSpawn(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents spawn", flag.ContinueOnError)
	harness := fs.String("harness", "", "provider/harness (claude|agy|codex)")
	backendFlag := fs.String("backend", "auto", "execution backend (auto|app|rex|tmux)")
	useRex := fs.Bool("rex", false, "shorthand for --backend rex")
	useTmux := fs.Bool("tmux", false, "shorthand for --backend tmux")
	name := fs.String("name", "", "friendly handle")
	device := fs.String("device", "", "target online fleet device")
	repoPath := fs.String("repo", "", "repository name or directory path")
	promptFlag := fs.String("prompt", "", "initial prompt")
	promptFile := fs.String("prompt-file", "", "read initial prompt from file")
	useStdin := fs.Bool("stdin", false, "read initial prompt from stdin")
	policyFlag := fs.String("policy", "auto", "permission policy (auto|bypass|safe)")
	model := fs.String("model", "", "optional model override")
	strategy := fs.String("strategy", "", "routing strategy (least_agents|round_robin)")
	watchFlag := fs.Bool("watch", false, "subscribe caller session to transitions")
	watchOn := fs.String("watch-on", "", "comma-separated watch events")
	watchOnce := fs.Bool("watch-once", false, "remove watch after first transition")
	sessionFlag := fs.String("session", "", "caller session ID for --watch")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if strings.TrimSpace(*harness) == "" {
		return fmt.Errorf("--harness is required (claude, agy, codex)")
	}
	if *useRex && *useTmux {
		return fmt.Errorf("--rex and --tmux cannot be combined")
	}
	backend := *backendFlag
	if *useRex {
		backend = agents.BackendRex
	} else if *useTmux {
		backend = agents.BackendTmux
	}
	pol, err := session.ParsePolicy(*policyFlag, session.PolicyAuto)
	if err != nil {
		return err
	}
	promptText, err := readSpawnPrompt(cio, *promptFlag, *promptFile, *useStdin)
	if err != nil {
		return err
	}
	var watchEvents []string
	if *watchOn != "" {
		watchEvents = strings.Split(*watchOn, ",")
	}
	watchOpts := spawnWatchOpts{
		Enabled:    *watchFlag,
		SessionSID: *sessionFlag,
		Events:     watchEvents,
		Once:       *watchOnce,
	}

	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.SpawnAgentResult
	err = client.Call(api, http.MethodPost, "/v1/sessions/spawn", core.SpawnAgentRequest{
		Source:   "cli",
		Harness:  *harness,
		Backend:  backend,
		Name:     *name,
		Device:   *device,
		Strategy: *strategy,
		Policy:   string(pol),
		Model:    *model,
		RepoPath: *repoPath,
		Prompt:   promptText,
		UseTmux:  backend == agents.BackendTmux,
	}, 30*time.Second, nil, &res)
	if err != nil {
		return writeCapabilityErrorJSONIfRequested(cio.Stdout, *jsonOut, err)
	}
	var watch *agents.Watch
	if watchOpts.Enabled {
		target := cmp.Or(res.SessionID, res.SessionName)
		if w, wErr := registerAgentWatch(api, watchOpts.SessionSID, target, res.TargetDevice, res.SessionName, watchOpts.Events, watchOpts.Once, true); wErr == nil {
			watch = w
		}
	}
	return printSpawnResult(cio, *jsonOut, res, watch)
}

func cmdAgentsClose(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents close", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents close TARGET [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.KillAgentResult
	if err := client.Call(api, http.MethodPost, "/v1/sessions/"+url.PathEscape(pos[0])+"/close", map[string]any{}, 30*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("closed %s (%s)\n", res.SessionID, res.Device)
	return nil
}

func cmdAgentsCloseAll(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents close-all", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "confirm closing all matching sessions")
	harness := fs.String("harness", "all", "harness filter (claude|agy|codex|all)")
	device := fs.String("device", "", "device filter")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected positional args: %s", strings.Join(pos, " "))
	}
	if !*yes {
		return fmt.Errorf("refusing to close all sessions without --yes")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res core.KillAllResult
	if err := client.Call(api, http.MethodPost, "/v1/sessions/close-all", map[string]string{
		"harness": *harness,
		"device":  *device,
	}, 30*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("closed %d session(s) (harness=%s)\n", res.Closed, res.Harness)
	return nil
}

func cmdAgentsWatches(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents watches", flag.ContinueOnError)
	target := fs.String("target", "", "filter by target")
	sessionFlag := fs.String("session", "", "filter by watcher session")
	assistantOnly := fs.Bool("assistant", false, "show assistant watches")
	all := fs.Bool("all", false, "show all watches")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents watches [--target TARGET] [--session SID] [--assistant] [--all] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *target != "" {
		q.Set("target", *target)
	}
	if *assistantOnly {
		q.Set("watcher", "assistant")
	} else if !*all && *sessionFlag != "" {
		q.Set("watcher", *sessionFlag)
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var res struct {
		Watches []agents.Watch `json:"watches"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/sessions/watches"+qs, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	if len(res.Watches) == 0 {
		cio.printf("no active watches\n")
		return nil
	}
	rows := [][]string{{"ID", "WATCHER", "TARGET", "EVENTS", "ONCE"}}
	for _, w := range res.Watches {
		tDesc := cmp.Or(w.TargetSession, strings.TrimPrefix(w.TargetDevice+"/"+w.TargetName, "/"))
		rows = append(rows, []string{
			w.ID, cmp.Or(w.WatcherSession, w.WatcherDevice, "-"), tDesc,
			strings.Join(w.Events, ","), fmt.Sprintf("%v", w.Once),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdAgentsUnwatch(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents unwatch", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "watcher session ID")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents unwatch WATCH_ID_OR_TARGET [--session SID] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *sessionFlag != "" {
		q.Set("watcher", *sessionFlag)
	}
	var res map[string]any
	idOrTarget := pos[0]
	u := "/v1/sessions/watches/" + url.PathEscape(idOrTarget)
	if !strings.HasPrefix(idOrTarget, "w-") {
		q.Set("target", idOrTarget)
		u = "/v1/sessions/watches/by-target"
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	if err := client.Call(api, http.MethodDelete, u, nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("deleted=%v\n", res["deleted"])
	return nil
}

func cmdAgentsWatch(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "ls", "list":
			return cmdAgentsWatches(args[1:], cio)
		case "rm", "delete":
			return cmdAgentsUnwatch(args[1:], cio)
		}
	}
	fs := flag.NewFlagSet("agents watch", flag.ContinueOnError)
	sessionFlag := fs.String("session", "", "watcher session ID")
	onFlag := fs.String("on", "", "comma-separated events to watch")
	onceFlag := fs.Bool("once", false, "trigger only once")
	waitFlag := fs.Bool("wait", false, "block synchronously until matching state transition")
	includeCur := fs.Bool("include-current", false, "for --wait, match immediately if current state matches")
	timeoutSec := fs.Float64("timeout", 55.0, "for --wait, timeout in seconds")
	deviceFlag := fs.String("device", "", "target device for pending watch")
	pendingFlag := fs.Bool("pending", false, "allow pending session not yet online")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents watch TARGET [flags]")
	}
	var events []string
	if *onFlag != "" {
		events = strings.Split(*onFlag, ",")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if *waitFlag {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var res agents.WatchWaitResult
		httpTimeout := time.Duration(max(*timeoutSec+10.0, 15.0) * float64(time.Second))
		if err := client.CallContext(ctx, api, http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target":          pos[0],
			"target_device":   *deviceFlag,
			"events":          events,
			"timeout":         *timeoutSec,
			"include_current": *includeCur,
			"allow_pending":   *pendingFlag,
		}, httpTimeout, nil, &res); err != nil {
			return err
		}
		if *jsonOut {
			return writeJSONOut(cio.Stdout, res)
		}
		if res.TimedOut || res.Event == nil {
			cio.printf("timed out waiting for %s\n", pos[0])
			return nil
		}
		cio.printf("%s -> %s (%s)\n", res.Event.SessionID, res.Event.NewState, cmp.Or(res.Event.LastAssistant, res.Event.Summary, "-"))
		return nil
	}
	w, err := registerAgentWatch(api, *sessionFlag, pos[0], *deviceFlag, "", events, *onceFlag, *pendingFlag)
	if err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, map[string]any{"watch": w})
	}
	tDesc := cmp.Or(w.TargetSession, strings.TrimPrefix(w.TargetDevice+"/"+w.TargetName, "/"))
	cio.printf("watching %s -> %s (id=%s events=%s once=%v)\n", tDesc, w.WatcherSession, w.ID, strings.Join(w.Events, ","), w.Once)
	return nil
}

func cmdAgentsPathsList(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths", flag.ContinueOnError)
	device := fs.String("device", "", "filter by fleet device name")
	query := fs.String("q", "", "filter by path, repo, or device substring")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents paths [--device D] [--q TEXT] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{}
	if *device != "" {
		q.Set("device", *device)
	}
	if *query != "" {
		q.Set("q", *query)
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	var resp struct {
		Paths      []agents.TrackedPath `json:"paths"`
		Repos      []string             `json:"repos"`
		Workspaces map[string][]string  `json:"workspaces"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/paths"+qs, nil, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, resp)
	}
	if len(resp.Paths) == 0 {
		cio.printf("no tracked directories or repos yet\n")
		return nil
	}
	rows := [][]string{{"DEVICE", "REPO", "SUBPATH", "PATH", "USES", "SOURCE", "LAST SEEN"}}
	for _, p := range resp.Paths {
		ls := p.LastSeen
		rows = append(rows, []string{
			p.Device, cmp.Or(p.Repo, "-"), cmp.Or(p.Subpath, "-"), p.Path,
			fmt.Sprintf("%d", p.UseCount), cmp.Or(p.Source, "-"), ago(&ls),
		})
	}
	printTable(cio.Stdout, rows)
	return nil
}

func cmdAgentsPathsAdd(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths add", flag.ContinueOnError)
	device := fs.String("device", "", "target fleet device (defaults to local device)")
	repo := fs.String("repo", "", "optional repository name")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents paths add PATH [--device D] [--repo R] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var res map[string]any
	if err := client.Call(api, http.MethodPost, "/v1/agents/paths", map[string]string{
		"device": strings.TrimSpace(*device),
		"path":   pos[0],
		"repo":   strings.TrimSpace(*repo),
	}, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	repoStr, _ := res["repo"].(string)
	cio.printf("tracked %s:%s (repo=%s)\n", res["device"], res["path"], cmp.Or(repoStr, "-"))
	return nil
}

func cmdAgentsPathsRemove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents paths rm", flag.ContinueOnError)
	device := fs.String("device", "", "target fleet device (defaults to local device)")
	jsonOut := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: fleet agents paths rm PATH [--device D] [--json]")
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	q := url.Values{"path": {pos[0]}}
	if *device != "" {
		q.Set("device", strings.TrimSpace(*device))
	}
	var res struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	if err := client.Call(api, http.MethodDelete, "/v1/agents/paths?"+q.Encode(), nil, 15*time.Second, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return writeJSONOut(cio.Stdout, res)
	}
	cio.printf("removed=%v\n", res.Deleted)
	return nil
}

func cmdAgentsPaths(args []string, cio *IO) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "add":
			return cmdAgentsPathsAdd(args[1:], cio)
		case "rm", "remove", "delete":
			return cmdAgentsPathsRemove(args[1:], cio)
		case "ls":
			return cmdAgentsPathsList(args[1:], cio)
		}
	}
	return cmdAgentsPathsList(args, cio)
}

func printRoutingConfig(cfg agents.RoutingConfig, cio *IO) {
	cio.printf("strategy=%s policy=%s devices=%s\n",
		cmp.Or(cfg.DefaultStrategy, agents.StrategyLeastAgents),
		cmp.Or(cfg.DefaultPolicy, string(session.PolicyAuto)),
		cmp.Or(strings.Join(cfg.DefaultDevices, ","), "-"),
	)
	cio.printf("%-16s %d\n", "workspaces:", len(cfg.Devices))
	devs := make([]string, 0, len(cfg.Devices))
	for d := range cfg.Devices {
		devs = append(devs, d)
	}
	sort.Strings(devs)
	for _, d := range devs {
		cio.printf("  %s -> %s\n", d, cfg.Devices[d].WorkspaceDir)
	}
}

func cmdAgentsRoutingWorkspace(api string, sub []string, cio *IO) error {
	var cur struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodGet, "/v1/agents/config", nil, 15*time.Second, nil, &cur); err != nil {
		return err
	}
	devs := map[string]agents.DeviceWorkspace{}
	maps.Copy(devs, cur.Config.Devices)
	switch {
	case len(sub) == 2 && sub[0] == "rm":
		delete(devs, sub[1])
	case len(sub) == 2:
		devs[sub[0]] = agents.DeviceWorkspace{WorkspaceDir: sub[1]}
	default:
		return fmt.Errorf("usage: fleet agents routing workspace DEVICE DIR | workspace rm DEVICE")
	}
	var resp struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/config", agents.RoutingConfigUpdate{
		Devices: devs,
	}, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	printRoutingConfig(resp.Config, cio)
	return nil
}

func cmdAgentsRoutingDefault(api string, args []string, cio *IO) error {
	fs := flag.NewFlagSet("agents routing default", flag.ContinueOnError)
	devicesFlag := fs.String("devices", "", "comma-separated default devices")
	strategyFlag := fs.String("strategy", "", "routing strategy (least_agents|round_robin)")
	policyFlag := fs.String("policy", "", "default permission policy (auto|bypass|safe)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: fleet agents routing default [--devices D1,D2] [--strategy S] [--policy P]")
	}
	upd := agents.RoutingConfigUpdate{}
	if *devicesFlag != "" {
		var list []string
		for d := range strings.SplitSeq(*devicesFlag, ",") {
			if trim := strings.TrimSpace(d); trim != "" {
				list = append(list, trim)
			}
		}
		upd.DefaultDevices = &list
	}
	if *strategyFlag != "" {
		upd.DefaultStrategy = strategyFlag
	}
	if *policyFlag != "" {
		upd.DefaultPolicy = policyFlag
	}
	var resp struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/agents/config", upd, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	printRoutingConfig(resp.Config, cio)
	return nil
}

func cmdAgentsRouting(args []string, cio *IO) error {
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "ls" || args[0] == "show" {
		var resp struct {
			Config agents.RoutingConfig `json:"config"`
		}
		if err := client.Call(api, http.MethodGet, "/v1/agents/config", nil, 15*time.Second, nil, &resp); err != nil {
			return err
		}
		printRoutingConfig(resp.Config, cio)
		return nil
	}
	switch args[0] {
	case "workspace":
		return cmdAgentsRoutingWorkspace(api, args[1:], cio)
	case "default":
		return cmdAgentsRoutingDefault(api, args[1:], cio)
	default:
		return fmt.Errorf("usage: fleet agents routing ls | workspace DEVICE DIR | workspace rm DEVICE | default [--devices D1,D2]")
	}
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
