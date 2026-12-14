package core

import (
	"fmt"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func (f *Fleet) revokeDevice(name string) error {
	f.approveMu.Lock()
	defer f.approveMu.Unlock()
	dev, err := f.existing(name)
	if err != nil {
		return err
	}
	if dev.Kind == "lighthouse" {
		return newFleetErr("the lighthouse can't be revoked", 409)
	}
	if !dev.Active() {
		return newFleetErr(fmt.Sprintf("%s is already revoked", name), 409)
	}
	if err := f.Registry.Revoke(name); err != nil {
		return err
	}
	f.postRevokeOrchestrate(name, dev)
	return nil
}

func (f *Fleet) postRevokeOrchestrate(name string, dev *registry.Device) {
	epoch := f.BumpRevocationEpoch()
	syncEpoch := f.BumpSyncEpoch()
	if f.Broker != nil {
		f.Broker.Disconnect(name)
	}
	if f.Agents != nil {
		_ = f.Agents.MarkNodeOffline(name)
		_, _ = f.Agents.CancelDeviceWatches(name)
	}
	f.NotifyEdgeStateChanged()
	_ = RequestSyncNowScoped(f.Root, "revoke:"+name, SyncScopeConfig)
	f.notifySyncNeeded(SyncPushEvent{
		Reason:          "revoke:" + name,
		Scope:           SyncScopeConfig,
		SyncEpoch:       syncEpoch,
		RevocationEpoch: epoch,
	})
	if f.OnDeviceRevoked != nil {
		f.OnDeviceRevoked(name, epoch)
	}
	if f.Events != nil {
		ip := ""
		fp := ""
		if dev != nil {
			ip = dev.IP
			fp = dev.Fingerprint
		}
		_, _, _ = f.Events.Publish(events.Event{
			Type:      "device.revoked",
			Severity:  "warn",
			Source:    "infra",
			Subject:   name,
			DedupeKey: fmt.Sprintf("device-revoked:%s:%d", name, epoch),
			Title:     "Device revoked: " + name,
			Summary:   fmt.Sprintf("Revoked %s (%s); pushed blocklist sync at epoch %d", name, ip, epoch),
			Payload: map[string]any{
				"device":           name,
				"ip":               ip,
				"fingerprint":      fp,
				"revocation_epoch": epoch,
			},
		})
	}
}
