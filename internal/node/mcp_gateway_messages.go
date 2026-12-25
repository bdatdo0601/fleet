package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

type messageGatewayArgs struct {
	Action         string   `json:"action"`
	To             string   `json:"to"`
	AgentID        string   `json:"agent_id"`
	SessionID      string   `json:"session_id"`
	Message        string   `json:"message"`
	Question       string   `json:"question"`
	Mode           string   `json:"mode"`
	From           string   `json:"from"`
	NoteAction     string   `json:"note_action"`
	Body           string   `json:"body"`
	Author         string   `json:"author"`
	Limit          *int     `json:"limit"`
	NextStep       string   `json:"next_step"`
	Status         string   `json:"status"`
	Channel        string   `json:"channel"`
	TopicID        string   `json:"topic_id"`
	TimeoutSeconds *float64 `json:"timeout_seconds"`
	Name           string   `json:"name"`
	IdempotencyKey string   `json:"idempotency_key"`
	Decisions      []string `json:"decisions"`
	Constraints    []string `json:"constraints"`
	OpenQuestions  []string `json:"open_questions"`
	ArtifactRefs   []string `json:"artifact_refs"`
	Outcome        string   `json:"outcome"`
}

func (d *Daemon) callGatewayMessage(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[messageGatewayArgs](rawArgs)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "follow_up":
		return d.callGatewayMessageFollowUp(ctx, a, meta)
	case "ask":
		return d.callGatewayMessageAsk(ctx, a)
	case "note":
		return d.callGatewayMessageNote(ctx, a, meta)
	case "handoff":
		return d.callGatewayMessageHandoff(ctx, a, meta)
	case "rename":
		return d.callGatewayMessageRename(ctx, a, meta)
	default:
		return nil, fmt.Errorf("unknown fleet_message action %q", strings.TrimSpace(a.Action))
	}
}

func (d *Daemon) callGatewayMessageFollowUp(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.To, a.AgentID))
	if target == "" {
		return nil, errors.New("to is required")
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	from := strings.TrimSpace(a.From)
	if from == "" {
		if _, ok := agents.ParseAssistantTarget(target); ok {
			from, _ = d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
		}
	}
	body := map[string]any{
		"message": a.Message,
		"mode":    a.Mode,
		"from":    from,
	}
	if k := strings.TrimSpace(a.IdempotencyKey); k != "" {
		body["idempotency_key"] = k
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/follow-up", body, 30*time.Second)
}

func (d *Daemon) callGatewayMessageAsk(ctx context.Context, a messageGatewayArgs) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.To, a.AgentID))
	if target == "" {
		return nil, errors.New("to is required")
	}
	q := strings.TrimSpace(cmp.Or(a.Question, a.Message))
	if q == "" {
		return nil, errors.New("question is required")
	}
	timeoutSec := 30.0
	if a.TimeoutSeconds != nil {
		timeoutSec = *a.TimeoutSeconds
	}
	httpTimeout := max(min(timeoutSec, 120.0)+10.0, 5.0)
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/ask", map[string]any{
		"question": q,
		"timeout":  timeoutSec,
		"from":     a.From,
	}, time.Duration(httpTimeout*float64(time.Second)))
}

func (d *Daemon) callGatewayMessageNote(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	target := strings.TrimSpace(cmp.Or(a.AgentID, a.To, a.SessionID))
	if target == "" {
		var rErr error
		target, rErr = d.resolveGatewayCallerSession(ctx, meta, "")
		if rErr != nil {
			return nil, rErr
		}
	}
	if target == "" {
		return nil, errors.New("agent_id is required")
	}
	sub := strings.ToLower(strings.TrimSpace(a.NoteAction))
	if sub == "" {
		if strings.TrimSpace(cmp.Or(a.Body, a.Message)) != "" {
			sub = "add"
		} else {
			sub = "list"
		}
	}
	p := "/v1/sessions/" + url.PathEscape(target) + "/notes"
	if sub == "list" {
		if a.Limit != nil && *a.Limit > 0 {
			p += "?limit=" + strconv.Itoa(*a.Limit)
		}
		return d.callGatewayAPI(ctx, http.MethodGet, p, nil, 30*time.Second)
	}
	return d.callGatewayAPI(ctx, http.MethodPost, p, map[string]string{
		"body":   cmp.Or(a.Body, a.Message),
		"author": a.Author,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayMessageHandoff(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	if strings.TrimSpace(a.Message) == "" {
		return nil, errors.New("message is required")
	}
	sid, rErr := d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
	if rErr != nil {
		return nil, rErr
	}
	body := map[string]any{
		"message":         a.Message,
		"next_step":       a.NextStep,
		"status":          a.Status,
		"channel":         a.Channel,
		"topic_id":        a.TopicID,
		"decisions":       a.Decisions,
		"constraints":     a.Constraints,
		"open_questions":  a.OpenQuestions,
		"artifact_refs":   a.ArtifactRefs,
		"outcome":         a.Outcome,
		"idempotency_key": strings.TrimSpace(a.IdempotencyKey),
	}
	if sid != "" {
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sid)+"/handoff", body, 30*time.Second)
	}
	body["harness"] = meta.Harness
	body["cwd"] = meta.CWD
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/handoff", body, 30*time.Second)
}

func (d *Daemon) callGatewayMessageRename(ctx context.Context, a messageGatewayArgs, meta mcpCallerMeta) (any, error) {
	if strings.TrimSpace(a.Name) == "" {
		return nil, errors.New("name is required")
	}
	target, rErr := d.resolveGatewayCallerSession(ctx, meta, cmp.Or(a.SessionID, a.AgentID))
	if rErr != nil {
		return nil, rErr
	}
	if target == "" {
		return nil, errors.New("session_id could not be inferred; pass session_id explicitly")
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/rename", map[string]string{
		"name": a.Name,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayWatch(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action         string   `json:"action"`
		Target         string   `json:"target"`
		TargetDevice   string   `json:"target_device"`
		TargetName     string   `json:"target_name"`
		Events         []string `json:"events"`
		Once           bool     `json:"once"`
		AllowPending   bool     `json:"allow_pending"`
		IncludeCurrent bool     `json:"include_current"`
		TimeoutSeconds *float64 `json:"timeout_seconds"`
		WatchID        string   `json:"watch_id"`
		SessionID      string   `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(cmp.Or(strings.TrimSpace(a.Action), "create"))
	switch action {
	case "list":
		q := url.Values{}
		if a.Target != "" {
			q.Set("target", a.Target)
		}
		qs := ""
		if enc := q.Encode(); enc != "" {
			qs = "?" + enc
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/watches"+qs, nil, 30*time.Second)
	case "delete":
		id := cmp.Or(strings.TrimSpace(a.WatchID), "by-target")
		q := url.Values{}
		if id == "by-target" && a.Target != "" {
			q.Set("target", a.Target)
		}
		qs := ""
		if enc := q.Encode(); enc != "" {
			qs = "?" + enc
		}
		return d.callGatewayAPI(ctx, http.MethodDelete, "/v1/sessions/watches/"+url.PathEscape(id)+qs, nil, 30*time.Second)
	case "wait":
		timeout := 30.0
		if a.TimeoutSeconds != nil && *a.TimeoutSeconds > 0 {
			timeout = *a.TimeoutSeconds
		}
		httpTimeout := max(min(timeout, 120.0)+10.0, 5.0)
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target":          a.Target,
			"target_device":   a.TargetDevice,
			"target_name":     a.TargetName,
			"events":          a.Events,
			"timeout":         timeout,
			"include_current": a.IncludeCurrent,
			"allow_pending":   a.AllowPending,
		}, time.Duration(httpTimeout*float64(time.Second)))
	case "create":
		sid, rErr := d.resolveGatewayCallerSession(ctx, meta, a.SessionID)
		if rErr != nil {
			return nil, rErr
		}
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/watches", map[string]any{
			"session_id":    sid,
			"target":        a.Target,
			"target_device": a.TargetDevice,
			"target_name":   a.TargetName,
			"events":        a.Events,
			"once":          a.Once,
			"allow_pending": a.AllowPending,
		}, 30*time.Second)
	default:
		return nil, fmt.Errorf("unknown fleet_watch action %q", action)
	}
}

func (d *Daemon) callGatewaySpawn(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Action    string `json:"action"`
		Harness   string `json:"harness"`
		Backend   string `json:"backend"`
		Device    string `json:"device"`
		RepoPath  string `json:"repo_path"`
		Name      string `json:"name"`
		Prompt    string `json:"prompt"`
		Policy    string `json:"policy"`
		Model     string `json:"model"`
		Strategy  string `json:"strategy"`
		DedupeKey string `json:"dedupe_key"`
		AgentID   string `json:"agent_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if strings.TrimSpace(a.AgentID) != "" && strings.TrimSpace(a.Harness) == "" {
			action = "close"
		} else {
			action = "spawn"
		}
	}
	switch action {
	case "spawn":
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/spawn", map[string]any{
			"source":     "mcp",
			"harness":    a.Harness,
			"backend":    a.Backend,
			"device":     a.Device,
			"repo_path":  a.RepoPath,
			"name":       a.Name,
			"prompt":     a.Prompt,
			"policy":     a.Policy,
			"model":      a.Model,
			"strategy":   a.Strategy,
			"dedupe_key": a.DedupeKey,
		}, 30*time.Second)
	case "close":
		target := strings.TrimSpace(a.AgentID)
		if target == "" {
			return nil, errors.New("agent_id is required for action='close'")
		}
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(target)+"/close", map[string]any{}, 30*time.Second)
	case "close_all":
		return d.callGatewayAPI(ctx, http.MethodPost, "/v1/sessions/close-all", map[string]string{
			"harness": a.Harness,
			"device":  a.Device,
		}, 30*time.Second)
	default:
		return nil, fmt.Errorf("unknown fleet_spawn action %q", action)
	}
}
