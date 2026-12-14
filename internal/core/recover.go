package core

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/pki"
)

// RecoverRequestPayload is encoded inside a FLEET RECOVER REQUEST block.
type RecoverRequestPayload struct {
	Name         string `json:"name"`
	Pubkey       string `json:"pubkey"`
	Reason       string `json:"reason,omitempty"`
	CertNotAfter string `json:"cert_not_after,omitempty"`
	RequestedAt  string `json:"requested_at,omitempty"`
}

// RecoverOpts configures admin approval of a remote device recovery request.
type RecoverOpts struct {
	Block       string `json:"block"`
	Passphrase  string `json:"passphrase"`
	AllowNewKey bool   `json:"allow_new_key,omitempty"`
}

// RecoverApprove validates a FLEET RECOVER REQUEST block, rejects revoked devices or mismatched
// keys (unless AllowNewKey is true), re-signs the device certificate, and returns a FLEET RECOVER RESPONSE.
func (f *Fleet) RecoverApprove(opts RecoverOpts) (ApproveResult, error) {
	var req RecoverRequestPayload
	if err := codes.Decode(codes.RecoverRequest, opts.Block, &req); err != nil {
		return ApproveResult{}, newFleetErr(err.Error(), 400)
	}
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if name == "" {
		return ApproveResult{}, newFleetErr("recovery request is missing device name", 400)
	}
	normPub, err := pki.NormalizePubkey(req.Pubkey)
	if err != nil {
		return ApproveResult{}, newFleetErr(err.Error(), 400)
	}

	dev, err := f.Registry.Get(name)
	if err != nil {
		return ApproveResult{}, err
	}
	if dev == nil {
		return ApproveResult{}, newFleetErr(fmt.Sprintf("%s is not registered in this fleet; use 'fleet approve' for new devices", name), 404)
	}
	if dev.Kind == "lighthouse" {
		return ApproveResult{}, newFleetErr("the lighthouse cannot be remotely recovered via recover-approve", 409)
	}
	if !dev.Active() {
		return ApproveResult{}, newFleetErr(fmt.Sprintf("%s is revoked and cannot recover", name), 403)
	}

	existingPub, pErr := pki.NormalizePubkey(dev.Pubkey)
	if pErr != nil || existingPub != normPub {
		if !opts.AllowNewKey {
			return ApproveResult{}, newFleetErr(fmt.Sprintf("public key mismatch for %s (pass allow_new_key=true only if host.key was regenerated)", name), 409)
		}
	}

	res, err := f.Approve(ApproveOpts{
		Name:       dev.Name,
		Pubkey:     normPub,
		Kind:       dev.Kind,
		Group:      dev.Grp,
		Profile:    dev.Profile,
		Passphrase: opts.Passphrase,
		Replace:    true,
	})
	if err != nil {
		return ApproveResult{}, err
	}
	// Re-encode response block using RecoverResponse label while preserving ApproveResult fields.
	respPayload := map[string]any{
		"name":   res.Name,
		"ip":     res.IP,
		"kind":   res.Kind,
		"group":  res.Group,
		"ca":     res.CA,
		"cert":   res.Cert,
		"ca_id":  res.CAID,
		"config": res.Config,
		"api":    res.API,
	}
	block, err := codes.Encode(codes.RecoverResponse, respPayload)
	if err != nil {
		return ApproveResult{}, err
	}
	res.ResponseBlock = block
	f.triggerConfigSync("recover:" + dev.Name)
	if f.Events != nil {
		_, _, _ = f.Events.Publish(events.Event{
			Type:      "device.recovered",
			Severity:  "info",
			Source:    "infra",
			Subject:   dev.Name,
			DedupeKey: fmt.Sprintf("device-recovered:%s:%s", dev.Name, cmp.Or(res.NotAfter, "now")),
			Title:     "Device certificate recovered: " + dev.Name,
			Summary:   fmt.Sprintf("Re-signed certificate for %s (%s)", dev.Name, res.IP),
			Payload:   map[string]any{"device": dev.Name, "ip": res.IP, "not_after": res.NotAfter, "reason": req.Reason},
		})
	}
	return res, nil
}
