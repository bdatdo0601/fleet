package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

func (d *Daemon) execRPCSpawn(ctx context.Context, rawParams json.RawMessage, resp *agents.RPCResponse) {
	var p agents.NodeSpawnParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		resp.Error = "invalid spawn params: " + err.Error()
		return
	}
	res, capErr, err := d.execSpawn(ctx, p)
	switch {
	case capErr != nil:
		resp.CapError = capErr
	case err != nil:
		resp.Error = err.Error()
		switch {
		case errors.Is(err, session.ErrSessionExists):
			resp.ErrorStatus = http.StatusConflict
		case errors.Is(err, session.ErrDirectoryNotFound):
			resp.ErrorStatus = http.StatusNotFound
		}
	default:
		resp.Result, _ = json.Marshal(res)
	}
}
