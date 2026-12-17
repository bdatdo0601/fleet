package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type peerGatewayArgs struct {
	Action         string   `json:"action"`
	AgentID        string   `json:"agent_id"`
	Device         string   `json:"device"`
	Repo           string   `json:"repo"`
	Harness        string   `json:"harness"`
	State          string   `json:"state"`
	IncludeClosed  bool     `json:"include_closed"`
	Detail         string   `json:"detail"`
	EventLimit     *int     `json:"event_limit"`
	Kinds          []string `json:"kinds"`
	Limit          *int     `json:"limit"`
	ArtifactAction string   `json:"artifact_action"`
	Kind           string   `json:"kind"`
	Path           string   `json:"path"`
	FinalOnly      bool     `json:"final_only"`
	LastN          int      `json:"last_n"`
	MaxChars       int      `json:"max_chars"`
}

func (d *Daemon) callGatewayPeers(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[peerGatewayArgs](rawArgs)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if action == "" {
		if strings.TrimSpace(a.AgentID) != "" {
			action = "inspect"
		} else {
			action = "list"
		}
	}
	switch action {
	case "providers":
		return d.callGatewayPeersProviders(ctx, a.Device)
	case "list":
		return d.callGatewayPeersList(ctx, a)
	case "inspect":
		id := strings.TrimSpace(a.AgentID)
		if id == "" {
			return nil, errors.New("agent_id is required for action='inspect'")
		}
		qs := ""
		if a.EventLimit != nil && *a.EventLimit > 0 {
			qs = "?event_limit=" + strconv.Itoa(*a.EventLimit)
		}
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+qs, nil, 30*time.Second)
	case "events":
		return d.callGatewayPeersEvents(ctx, a)
	case "artifacts":
		return d.callGatewayPeersArtifacts(ctx, a)
	default:
		return nil, fmt.Errorf("unknown fleet_peers action %q", action)
	}
}

func (d *Daemon) callGatewayPeersProviders(ctx context.Context, device string) (any, error) {
	out, err := d.callGatewayAPI(ctx, http.MethodGet, "/v1/providers", nil, 15*time.Second)
	want := strings.TrimSpace(device)
	if err != nil || want == "" {
		return out, err
	}
	if m, ok := out.(map[string]any); ok {
		if nodes, ok := m["nodes"].([]any); ok {
			filtered := make([]any, 0, 1)
			for _, n := range nodes {
				if nm, ok := n.(map[string]any); ok {
					if dev, _ := nm["device"].(string); strings.EqualFold(dev, want) {
						filtered = append(filtered, n)
					}
				}
			}
			m["nodes"] = filtered
		}
		return m, nil
	}
	return out, nil
}

func (d *Daemon) callGatewayPeersList(ctx context.Context, a peerGatewayArgs) (any, error) {
	q := url.Values{}
	for k, v := range map[string]string{"device": a.Device, "repo": a.Repo, "harness": a.Harness, "state": a.State} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if a.IncludeClosed {
		q.Set("include_closed", "true")
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	res, err := d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions"+qs, nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return compactGatewayPeersList(res, a.Detail), nil
}

func (d *Daemon) callGatewayPeersEvents(ctx context.Context, a peerGatewayArgs) (any, error) {
	id := strings.TrimSpace(a.AgentID)
	if id == "" {
		return nil, errors.New("agent_id is required for action='events'")
	}
	q := url.Values{}
	if len(a.Kinds) > 0 {
		q.Set("kinds", strings.Join(a.Kinds, ","))
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/events"+qs, nil, 30*time.Second)
}

func (d *Daemon) callGatewayPeersArtifacts(ctx context.Context, a peerGatewayArgs) (any, error) {
	id := strings.TrimSpace(a.AgentID)
	if id == "" {
		return nil, errors.New("agent_id is required for action='artifacts'")
	}
	sub := strings.ToLower(strings.TrimSpace(a.ArtifactAction))
	if sub == "" {
		if a.Kind != "" || a.Path != "" || a.FinalOnly || a.LastN > 0 {
			sub = "read"
		} else {
			sub = "list"
		}
	}
	base := "/v1/sessions/" + url.PathEscape(id)
	if sub == "list" {
		return d.callGatewayAPI(ctx, http.MethodGet, base+"/artifacts", nil, 30*time.Second)
	}
	q := url.Values{}
	if a.Kind != "" {
		q.Set("kind", a.Kind)
	}
	if a.Path != "" {
		q.Set("path", a.Path)
	}
	if a.FinalOnly {
		q.Set("final_only", "1")
	}
	if a.LastN > 0 {
		q.Set("last_n", strconv.Itoa(a.LastN))
	}
	if a.MaxChars > 0 {
		q.Set("max_chars", strconv.Itoa(a.MaxChars))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, base+"/artifacts/read"+qs, nil, 30*time.Second)
}
