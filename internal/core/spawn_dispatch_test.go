package core

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestSpawnRepoRouting(t *testing.T) {
	f, _ := setupTwoNodeSpawnFleet(t)
	cfg := agents.RoutingConfig{
		DefaultDevices: []string{"laptop", "workstation"},
		Devices: map[string]agents.DeviceWorkspace{
			"laptop":      {WorkspaceDir: "~/src"},
			"workstation": {WorkspaceDir: "~/work"},
		},
	}
	if err := agents.SaveRoutingConfig(f.AgentConfigPath, cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []struct{ device, dir, repo string }{
		{"laptop", "~/other/api", "api"},
		{"workstation", "/home/user/work/api", "api"},
		{"laptop", "~/src/stale", "stale"},
		{"workstation", "~/work/stale", "stale"},
	} {
		if err := f.Agents.RecordPath(path.device, path.dir, path.repo, "manual", true); err != nil {
			t.Fatal(err)
		}
	}

	var calls []string
	for _, dev := range cfg.DefaultDevices {
		f.Broker.Register(dev, &fakeCoreNodeConn{broker: f.Broker, handler: func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return agents.RPCResponse{Error: err.Error()}
			}
			calls = append(calls, dev+":"+p.RepoPath)
			if dev == "laptop" {
				if p.Name == "unknown" {
					return agents.RPCResponse{Error: "launch failed"}
				}
				return agents.RPCResponse{Error: "directory does not exist: " + p.RepoPath, ErrorStatus: http.StatusNotFound}
			}
			return agents.RPCResponse{Result: json.RawMessage(`{"backend":"rex","raw_id":"launched"}`)}
		}}, agents.NodeHello{Device: dev, Providers: agents.DefaultProviderProfiles()})
	}

	for _, tc := range []struct {
		name, repo, device string
		want               []string
		wantErr            bool
	}{
		{"exact", "api", "", []string{"workstation:~/work/api"}, false},
		{"retry", "stale", "", []string{"laptop:~/src/stale", "workstation:~/work/stale"}, false},
		{"pinned", "stale", "laptop", []string{"laptop:~/src/stale"}, true},
		{"unknown", "stale", "", []string{"laptop:~/src/stale"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = nil
			res, err := f.SpawnAgent(t.Context(), InternalAdminCaller(), SpawnAgentRequest{
				Name: tc.name, Harness: "codex", RepoPath: tc.repo, Device: tc.device, Scope: tc.name, DedupeKey: tc.name,
			})
			if (err != nil) != tc.wantErr || !slices.Equal(calls, tc.want) {
				t.Fatalf("calls=%v, result=%+v, err=%v", calls, res, err)
			}
			receipt, lookupErr := f.Agents.LookupSpawnDedup(tc.name, "")
			if lookupErr != nil {
				t.Fatal(lookupErr)
			}
			if tc.wantErr {
				if receipt != nil {
					t.Fatalf("left pending receipt: %+v", receipt)
				}
			} else if receipt == nil || receipt.Pending || receipt.TargetDevice != "workstation" || res.TargetDevice != "workstation" {
				t.Fatalf("result=%+v, receipt=%+v", res, receipt)
			}
		})
	}
}
