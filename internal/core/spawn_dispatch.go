package core

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/bdatdo0601/fleet/internal/agents"
)

// Only the node's pre-launch directory check returns 404 from node.spawn.
// A timeout or a generic launch error could already have started a session.
func (f *Fleet) remainingSpawnDevices(candidates []string, device string, launch agents.NodeSpawnParams, err error) []string {
	ae, ok := errors.AsType[*agents.AgentError](err)
	if !ok || ae.Status != http.StatusNotFound || launch.CreateRepoDir {
		return nil
	}
	return slices.DeleteFunc(candidates, func(d string) bool { return d == device || !f.Broker.IsOnline(d) })
}

func (f *Fleet) dispatchSpawn(ctx context.Context, device string, launch agents.NodeSpawnParams, allowedDevices []string, dedupeKey, messageKey string) (agents.NodeSpawnResult, error) {
	dedup := (dedupeKey != "" || messageKey != "") && f.Agents != nil
	if dedup {
		_ = f.Agents.RecordPendingSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			TargetDevice:   device,
			Harness:        launch.Harness,
			Backend:        launch.Backend,
			SessionName:    launch.Name,
			RepoPath:       launch.RepoPath,
			AllowedDevices: allowedDevices,
		})
	}
	var result agents.NodeSpawnResult
	err := f.Broker.Call(ctx, device, agents.RPCNodeSpawn, launch, &result)
	return result, err
}
