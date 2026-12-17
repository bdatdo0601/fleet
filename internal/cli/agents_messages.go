package cli

import (
	"cmp"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
)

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
