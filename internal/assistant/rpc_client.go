package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const maxRPCPayloadBytes = 16 << 20

// FleetRPCClient talks to the owner daemon's scoped fleet-rpc.sock over a Unix domain socket.
type FleetRPCClient struct {
	sockPath string
	token    string
	http     *http.Client
	sseHTTP  *http.Client
}

// NewFleetRPCClient constructs a client for fleet-rpc.sock authenticated with rpcToken.
func NewFleetRPCClient(sockPath, rpcToken string) *FleetRPCClient {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sockPath)
	}
	return &FleetRPCClient{
		sockPath: sockPath,
		token:    strings.TrimSpace(rpcToken),
		http: &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				DialContext:         dial,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
		},
		sseHTTP: &http.Client{
			Transport: &http.Transport{
				DialContext: dial,
			},
		},
	}
}

// LoadRPCToken reads a hex Bearer token from disk (trimmed).
func LoadRPCToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", fmt.Errorf("empty RPC token at %s", path)
	}
	return tok, nil
}

func (c *FleetRPCClient) call(ctx context.Context, path string, in, out any) error {
	var bodyReader io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	} else {
		bodyReader = bytes.NewReader([]byte("{}"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://fleet-rpc"+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return newErr(fmt.Sprintf("fleet-rpc %s unavailable: %v", path, err), http.StatusServiceUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCPayloadBytes+1))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errPayload struct {
			Error  string `json:"error"`
			Status int    `json:"status"`
		}
		_ = json.Unmarshal(raw, &errPayload)
		msg := strings.TrimSpace(errPayload.Error)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		st := errPayload.Status
		if st == 0 {
			st = resp.StatusCode
		}
		return newErr(msg, st)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// NewRemoteOPReader returns an OPReaderFunc that resolves op:// references in memory on the owner daemon.
func NewRemoteOPReader(c *FleetRPCClient) OPReaderFunc {
	return func(ctx context.Context, ref string) (string, error) {
		var res struct {
			Value string `json:"value"`
		}
		if err := c.call(ctx, "/rpc/v1/op/read", map[string]string{"ref": ref}, &res); err != nil {
			return "", err
		}
		return res.Value, nil
	}
}

// NewRemotePluginLoader returns a PluginLoaderFunc that fetches installed plugin metadata and skills from fleet-rpc.sock.
func NewRemotePluginLoader(c *FleetRPCClient) PluginLoaderFunc {
	return func(ctx context.Context) (PluginSnapshot, error) {
		var snap PluginSnapshot
		if err := c.call(ctx, "/rpc/v1/plugins/snapshot", struct{}{}, &snap); err != nil {
			return PluginSnapshot{}, err
		}
		return snap, nil
	}
}

// RemoteOPChecker verifies owner-side 1Password CLI status and configured vaults via fleet-rpc.sock.
func RemoteOPChecker(c *FleetRPCClient) func(ctx context.Context, _ string) (string, bool, string, error) {
	return func(ctx context.Context, _ string) (string, bool, string, error) {
		var res struct {
			Bin     string `json:"bin"`
			Authed  bool   `json:"authed"`
			Account string `json:"account"`
			Error   string `json:"error,omitempty"`
		}
		if err := c.call(ctx, "/rpc/v1/op/check", nil, &res); err != nil {
			return "", false, "", err
		}
		if res.Error != "" {
			return res.Bin, res.Authed, res.Account, errors.New(res.Error)
		}
		return res.Bin, res.Authed, res.Account, nil
	}
}

// RemoteOPVaultLister lists accessible 1Password vaults via fleet-rpc.sock.
func RemoteOPVaultLister(c *FleetRPCClient) func(ctx context.Context, _ string) ([]OPVaultMeta, error) {
	return func(ctx context.Context, _ string) ([]OPVaultMeta, error) {
		var out []OPVaultMeta
		if err := c.call(ctx, "/rpc/v1/op/vaults", nil, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
}

// NewRemoteOPClient returns an OPClient that runs metadata and store operations on the owner daemon via fleet-rpc.sock.
func NewRemoteOPClient(c *FleetRPCClient) OPClient {
	return OPClient{
		ListItems: func(ctx context.Context, vault string) ([]OPItemMeta, error) {
			var out []OPItemMeta
			if err := c.call(ctx, "/rpc/v1/op/items", map[string]string{"vault": vault}, &out); err != nil {
				return nil, err
			}
			if out == nil {
				return []OPItemMeta{}, nil
			}
			return out, nil
		},
		GetItemMeta: func(ctx context.Context, item, vault string) (OPItemDetailMeta, error) {
			var out OPItemDetailMeta
			if err := c.call(ctx, "/rpc/v1/op/item-meta", map[string]string{"item": item, "vault": vault}, &out); err != nil {
				return OPItemDetailMeta{}, err
			}
			return out, nil
		},
		StoreItem: func(ctx context.Context, vault, title, category, itemURL string, fields map[string]string) (OPItemDetailMeta, error) {
			var out OPItemDetailMeta
			req := struct {
				Vault    string            `json:"vault"`
				Title    string            `json:"title"`
				Category string            `json:"category,omitempty"`
				URL      string            `json:"url,omitempty"`
				Fields   map[string]string `json:"fields,omitempty"`
			}{
				Vault:    vault,
				Title:    title,
				Category: category,
				URL:      itemURL,
				Fields:   fields,
			}
			if err := c.call(ctx, "/rpc/v1/op/store", req, &out); err != nil {
				return OPItemDetailMeta{}, err
			}
			return out, nil
		},
	}
}

// RemoteOBFinder locates obsidian-headless (`ob`) locally or via the owner daemon's fleet-rpc.sock.
func RemoteOBFinder(c *FleetRPCClient) func() string {
	return func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		home, _ := os.UserHomeDir()
		if local := FindOBBinaryCtx(ctx, home); local != "" {
			return local
		}
		var res struct {
			Bin string `json:"bin"`
		}
		if err := c.call(ctx, "/rpc/v1/doctor/obsidian", map[string]string{}, &res); err != nil {
			return ""
		}
		return strings.TrimSpace(res.Bin)
	}
}

// RemoteOBRunningChecker checks whether obsidian-headless sync is running under the assistant user or owner LaunchAgent.
func RemoteOBRunningChecker(c *FleetRPCClient) func(name, vaultPath string) bool {
	return func(name, vaultPath string) bool {
		if DefaultOBRunningFor(name, vaultPath) {
			return true
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var res struct {
			Running bool `json:"running"`
		}
		if err := c.call(ctx, "/rpc/v1/doctor/obsidian", map[string]string{
			"name":       name,
			"vault_path": vaultPath,
		}, &res); err != nil {
			return false
		}
		return res.Running
	}
}

// RemoteFleetDeps implements FleetDeps over the owner's fleet-rpc.sock.
type RemoteFleetDeps struct {
	client *FleetRPCClient

	subMu      sync.Mutex
	subs       map[chan events.Event]struct{}
	streamStop context.CancelFunc
	streamWG   sync.WaitGroup
}

// NewRemoteFleetDeps constructs a RemoteFleetDeps client backed by fleet-rpc.sock.
func NewRemoteFleetDeps(c *FleetRPCClient) *RemoteFleetDeps {
	return &RemoteFleetDeps{
		client: c,
		subs:   make(map[chan events.Event]struct{}),
	}
}

// Close stops any active SSE event stream subscription.
func (d *RemoteFleetDeps) Close() {
	d.subMu.Lock()
	stop := d.streamStop
	d.streamStop = nil
	d.subMu.Unlock()
	if stop != nil {
		stop()
	}
	d.streamWG.Wait()
}

// IsTrustedDevice queries the owner registry whether device holds admin or lighthouse privilege.
func (d *RemoteFleetDeps) IsTrustedDevice(device string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var res struct {
		Trusted bool `json:"trusted"`
	}
	if err := d.client.call(ctx, "/rpc/v1/devices/trusted", map[string]string{"device": device}, &res); err != nil {
		return false
	}
	return res.Trusted
}

func (d *RemoteFleetDeps) ListProviders() (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListProviders", nil, &out)
}

func (d *RemoteFleetDeps) ListDeviceNames() []string {
	var out []string
	_ = d.client.call(context.Background(), "/rpc/v1/deps/ListDeviceNames", nil, &out)
	return out
}

func (d *RemoteFleetDeps) ListAgents(device, repo, harness, state string, includeStale bool) (any, error) {
	var out any
	err := d.client.call(context.Background(), "/rpc/v1/deps/ListAgents", map[string]any{
		"device":        device,
		"repo":          repo,
		"harness":       harness,
		"state":         state,
		"include_stale": includeStale,
	}, &out)
	return out, err
}

func (d *RemoteFleetDeps) InspectAgent(target string) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/InspectAgent", map[string]any{"target": target}, &out)
}

func (d *RemoteFleetDeps) ListSessionEvents(target string, kinds []string, limit int) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListSessionEvents", map[string]any{
		"target": target,
		"kinds":  kinds,
		"limit":  limit,
	}, &out)
}

func (d *RemoteFleetDeps) ListSessionArtifacts(target string) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListSessionArtifacts", map[string]any{"target": target}, &out)
}

func (d *RemoteFleetDeps) ReadSessionArtifact(ctx context.Context, target, kind, path string, finalOnly bool, lastN, maxChars int) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/ReadSessionArtifact", map[string]any{
		"target":     target,
		"kind":       kind,
		"path":       path,
		"final_only": finalOnly,
		"last_n":     lastN,
		"max_chars":  maxChars,
	}, &out)
}

func (d *RemoteFleetDeps) ListSessionNotes(target string, limit int) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListSessionNotes", map[string]any{"target": target, "limit": limit}, &out)
}

func (d *RemoteFleetDeps) AddSessionNote(target, author, body string) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/AddSessionNote", map[string]any{
		"target": target,
		"author": author,
		"body":   body,
	}, &out)
}

func (d *RemoteFleetDeps) FetchAgentTranscript(ctx context.Context, req AgentTranscriptRequest) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/FetchAgentTranscript", req, &out)
}

func (d *RemoteFleetDeps) FollowUpAgent(ctx context.Context, fromChannel, to, message, mode string) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/FollowUpAgent", map[string]any{
		"from_channel": fromChannel,
		"to":           to,
		"message":      message,
		"mode":         mode,
	}, &out)
}

func (d *RemoteFleetDeps) RespondPendingAgent(ctx context.Context, fromChannel, target string, req AgentRespondRequest) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/RespondPendingAgent", map[string]any{
		"from_channel": fromChannel,
		"target":       target,
		"req":          req,
	}, &out)
}

func (d *RemoteFleetDeps) AskAgent(ctx context.Context, fromChannel, to, question string, timeoutSec float64) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/AskAgent", map[string]any{
		"from_channel": fromChannel,
		"to":           to,
		"question":     question,
		"timeout_sec":  timeoutSec,
	}, &out)
}

func (d *RemoteFleetDeps) ListPaths(device, query string, limit int) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListPaths", map[string]any{
		"device": device,
		"query":  query,
		"limit":  limit,
	}, &out)
}

func (d *RemoteFleetDeps) SpawnAgent(ctx context.Context, req SpawnAgentRequest) (SpawnAgentResult, error) {
	var out SpawnAgentResult
	return out, d.client.call(ctx, "/rpc/v1/deps/SpawnAgent", req, &out)
}

func (d *RemoteFleetDeps) KillAgent(ctx context.Context, sessionID string) (any, error) {
	var out any
	return out, d.client.call(ctx, "/rpc/v1/deps/KillAgent", map[string]any{"session_id": sessionID}, &out)
}

func (d *RemoteFleetDeps) WatchAgent(req AgentWatchRequest) (AgentWatchInfo, error) {
	var out AgentWatchInfo
	return out, d.client.call(context.Background(), "/rpc/v1/deps/WatchAgent", req, &out)
}

func (d *RemoteFleetDeps) ListWatches(channelID string) ([]AgentWatchInfo, error) {
	var out []AgentWatchInfo
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListWatches", map[string]any{"channel_id": channelID}, &out)
}

func (d *RemoteFleetDeps) DeleteWatch(channelID, idOrTarget string) (int, error) {
	var out struct {
		Deleted int `json:"deleted"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/DeleteWatch", map[string]any{
		"channel_id":   channelID,
		"id_or_target": idOrTarget,
	}, &out)
	return out.Deleted, err
}

func (d *RemoteFleetDeps) SweepStaleAgents(now time.Time) {
	_ = d.client.call(context.Background(), "/rpc/v1/deps/SweepStaleAgents", map[string]any{"now": now}, nil)
}

func (d *RemoteFleetDeps) SystemHealth() (map[string]any, error) {
	var out map[string]any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/SystemHealth", nil, &out)
}

func (d *RemoteFleetDeps) LighthouseWorkerStatus() LighthouseWorkerStatus {
	var out LighthouseWorkerStatus
	_ = d.client.call(context.Background(), "/rpc/v1/deps/LighthouseWorkerStatus", nil, &out)
	return out
}

func (d *RemoteFleetDeps) MemorySearch(query, scope, kind, tier string, limit int) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/MemorySearch", map[string]any{
		"query": query,
		"scope": scope,
		"kind":  kind,
		"tier":  tier,
		"limit": limit,
	}, &out)
}

func (d *RemoteFleetDeps) MemoryGet(scope, key string) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/MemoryGet", map[string]any{"scope": scope, "key": key}, &out)
}

func (d *RemoteFleetDeps) MemorySet(scope, key, kind, tier, summary, body string) (any, error) {
	var out any
	return out, d.client.call(context.Background(), "/rpc/v1/deps/MemorySet", map[string]any{
		"scope":   scope,
		"key":     key,
		"kind":    kind,
		"tier":    tier,
		"summary": summary,
		"body":    body,
	}, &out)
}

func (d *RemoteFleetDeps) MemoryContext(repo, device string) (string, error) {
	var out struct {
		Rendered string `json:"rendered"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryContext", map[string]any{"repo": repo, "device": device}, &out)
	return out.Rendered, err
}

func (d *RemoteFleetDeps) MemoryAssistantContext(channelID string) (string, error) {
	var out struct {
		Rendered string `json:"rendered"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryAssistantContext", map[string]any{"channel_id": channelID}, &out)
	return out.Rendered, err
}

func (d *RemoteFleetDeps) MemoryTriageContext() (map[string]any, error) {
	var out map[string]any
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryTriageContext", nil, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryReconcile(writes []memory.ReconcileWrite) ([]memory.ReconcileItemResult, error) {
	var out []memory.ReconcileItemResult
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryReconcile", map[string]any{"writes": writes}, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemorySuppress(scope, key string, expectedRev *int, reason string) (any, error) {
	var out any
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemorySuppress", map[string]any{
		"scope": scope, "key": key, "expected_revision": expectedRev, "reason": reason,
	}, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryListEvidence(scope, key string, limit int) (any, error) {
	var out any
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryListEvidence", map[string]any{
		"scope": scope, "key": key, "limit": limit,
	}, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryAddEvidence(scope, key string, p memory.AddEvidenceParams) (any, error) {
	var out any
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryAddEvidence", map[string]any{
		"scope": scope, "key": key, "evidence": p,
	}, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryPolicy() (memory.Policy, error) {
	var out memory.Policy
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryPolicy", nil, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryAddObservation(p memory.ObservationParams) (memory.Observation, bool, error) {
	var out struct {
		Observation memory.Observation `json:"observation"`
		Inserted    bool               `json:"inserted"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryAddObservation", p, &out)
	return out.Observation, out.Inserted, err
}

func (d *RemoteFleetDeps) MemorySyncWikiResource(p memory.WikiResourceParams) (memory.Item, error) {
	var out memory.Item
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemorySyncWikiResource", p, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryArchiveMissingWikiResources(wikiID string, presentKeys map[string]bool) (int, error) {
	var out struct {
		Archived int `json:"archived"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryArchiveMissingWikiResources", map[string]any{
		"wiki_id": wikiID, "present_keys": presentKeys,
	}, &out)
	return out.Archived, err
}

func (d *RemoteFleetDeps) MemoryRecordUsage(p memory.UsageParams) (memory.Item, error) {
	var out memory.Item
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryRecordUsage", p, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryAddEdge(srcScope, srcKey, rel, dstScope, dstKey, reason string) (memory.EdgeView, error) {
	var out memory.EdgeView
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryAddEdge", map[string]any{
		"src_scope": srcScope, "src_key": srcKey, "rel": rel, "dst_scope": dstScope, "dst_key": dstKey, "reason": reason,
	}, &out)
	return out, err
}

func (d *RemoteFleetDeps) MemoryGetGraph(f memory.GraphFilter) (memory.SubgraphResult, error) {
	var out memory.SubgraphResult
	err := d.client.call(context.Background(), "/rpc/v1/deps/MemoryGetGraph", f, &out)
	return out, err
}

func (d *RemoteFleetDeps) ListEvents(f events.Filter) ([]events.Event, error) {
	var out []events.Event
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListEvents", f, &out)
}

func (d *RemoteFleetDeps) ObservedEventCategories(limit int) ([]events.ObservedEventCategory, error) {
	var out []events.ObservedEventCategory
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ObservedEventCategories", map[string]any{"limit": limit}, &out)
}

func (d *RemoteFleetDeps) OwnerPolicy() (OwnerPolicy, error) {
	var out OwnerPolicy
	return out, d.client.call(context.Background(), "/rpc/v1/deps/OwnerPolicy", nil, &out)
}

func (d *RemoteFleetDeps) GrantHostPathACL(ctx context.Context, path, mode, reason, approvalID, ticket, argsJSON string) (POSIXPathGrant, error) {
	var out POSIXPathGrant
	return out, d.client.call(ctx, "/rpc/v1/host/grant-acl", map[string]any{
		"path":        path,
		"mode":        mode,
		"reason":      reason,
		"approval_id": approvalID,
		"ticket":      ticket,
		"args_json":   argsJSON,
	}, &out)
}

func (d *RemoteFleetDeps) PublishEvent(ev events.Event) (events.Event, bool, error) {
	var out struct {
		Event    events.Event `json:"event"`
		Inserted bool         `json:"inserted"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/PublishEvent", ev, &out)
	return out.Event, out.Inserted, err
}

func (d *RemoteFleetDeps) TriggerReleaseCheck(reason string) error {
	return d.client.call(context.Background(), "/rpc/v1/deps/TriggerReleaseCheck", map[string]any{"reason": reason}, nil)
}

func (d *RemoteFleetDeps) RecordDeadEvent(ev events.DeadEvent) (events.DeadEvent, error) {
	var out events.DeadEvent
	return out, d.client.call(context.Background(), "/rpc/v1/deps/RecordDeadEvent", ev, &out)
}

func (d *RemoteFleetDeps) ListDeadEvents(f events.DeadEventFilter) ([]events.DeadEvent, error) {
	var out []events.DeadEvent
	return out, d.client.call(context.Background(), "/rpc/v1/deps/ListDeadEvents", f, &out)
}

func (d *RemoteFleetDeps) GetDeadEvent(id int64) (*events.DeadEvent, error) {
	var out *events.DeadEvent
	return out, d.client.call(context.Background(), "/rpc/v1/deps/GetDeadEvent", map[string]any{"id": id}, &out)
}

func (d *RemoteFleetDeps) MarkDeadEventStatus(id int64, status, note string) (events.DeadEvent, error) {
	var out events.DeadEvent
	return out, d.client.call(context.Background(), "/rpc/v1/deps/MarkDeadEventStatus", map[string]any{"id": id, "status": status, "note": note}, &out)
}

func (d *RemoteFleetDeps) GetConsumerCursor(consumerName string) (int64, bool, error) {
	var out struct {
		Cursor int64 `json:"cursor"`
		Found  bool  `json:"found"`
	}
	err := d.client.call(context.Background(), "/rpc/v1/deps/GetConsumerCursor", map[string]any{"consumer_name": consumerName}, &out)
	return out.Cursor, out.Found, err
}

func (d *RemoteFleetDeps) SetConsumerCursor(consumerName string, lastEventID int64) error {
	return d.client.call(context.Background(), "/rpc/v1/deps/SetConsumerCursor", map[string]any{"consumer_name": consumerName, "last_event_id": lastEventID}, nil)
}

func (d *RemoteFleetDeps) TriggerPluginUpdateCheck(name, reason string) error {
	return d.client.call(context.Background(), "/rpc/v1/deps/TriggerPluginUpdateCheck", map[string]any{"name": name, "reason": reason}, nil)
}

// NotifyCatalogChanged notifies the owner daemon that synced skills or MCP exposure changed.
func (d *RemoteFleetDeps) NotifyCatalogChanged(ctx context.Context) error {
	return d.client.call(ctx, "/rpc/v1/notify-catalog-changed", nil, nil)
}

func (d *RemoteFleetDeps) SubscribeEvents() chan events.Event {
	ch := make(chan events.Event, 64)
	d.subMu.Lock()
	if d.subs == nil {
		d.subs = make(map[chan events.Event]struct{})
	}
	d.subs[ch] = struct{}{}
	needStart := d.streamStop == nil
	if needStart {
		ctx, cancel := context.WithCancel(context.Background())
		d.streamStop = cancel
		d.streamWG.Add(1)
		go d.runEventStreamLoop(ctx)
	}
	d.subMu.Unlock()
	return ch
}

func (d *RemoteFleetDeps) UnsubscribeEvents(ch chan events.Event) {
	if ch == nil {
		return
	}
	d.subMu.Lock()
	delete(d.subs, ch)
	stopStream := len(d.subs) == 0 && d.streamStop != nil
	var stop context.CancelFunc
	if stopStream {
		stop = d.streamStop
		d.streamStop = nil
	}
	d.subMu.Unlock()
	close(ch)
	if stop != nil {
		stop()
		d.streamWG.Wait()
	}
}

func (d *RemoteFleetDeps) runEventStreamLoop(ctx context.Context) {
	defer d.streamWG.Done()
	for ctx.Err() == nil {
		_ = d.readEventStreamOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (d *RemoteFleetDeps) readEventStreamOnce(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://fleet-rpc/rpc/v1/events/stream", nil)
	if err != nil {
		return err
	}
	if d.client.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.client.token)
	}
	resp, err := d.client.sseHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("event stream HTTP %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "{}" {
			continue
		}
		var ev events.Event
		if json.Unmarshal([]byte(payload), &ev) != nil {
			continue
		}
		d.subMu.Lock()
		for ch := range d.subs {
			select {
			case ch <- ev:
			default:
			}
		}
		d.subMu.Unlock()
	}
	return sc.Err()
}

// RecordInferenceCall forwards one normalized assistant inference record over fleet-rpc.sock to the owner observability hose.
func (c *FleetRPCClient) RecordInferenceCall(ctx context.Context, rec telemetry.InferenceCall) error {
	if c == nil {
		return errors.New("fleet-rpc client unavailable")
	}
	return c.call(ctx, "/rpc/v1/telemetry/inference", rec, nil)
}
