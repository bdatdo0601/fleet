package server

import (
	"errors"
	"net"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/auth"
)

const rexReopenCooldown = 2 * time.Second

func leaseService(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), vncServiceName) {
		return vncServiceName
	}
	return "rex"
}

func parseRexTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// RestoreActiveLeases reloads non-revoked, unexpired Rex leases from SQLite into memory.
// Leases that have already passed their absolute expiry or idle timeout are marked revoked in SQLite.
func (h *RexHub) RestoreActiveLeases() int {
	if h == nil || h.fleet == nil || h.fleet.Registry == nil {
		return 0
	}
	now := h.now()
	rows, err := h.fleet.Registry.ListActiveRexLeases(now.Format("2006-01-02T15:04:05+00:00"))
	if err != nil {
		return 0
	}
	restored := 0
	var toReopen []*activeRexLease
	for _, row := range rows {
		exp, ok := parseRexTimestamp(row.ExpiresAt)
		if !ok || !now.Before(exp) {
			_ = h.fleet.Registry.RevokeRexLease(row.ID, "expired")
			continue
		}
		lastAct, ok := parseRexTimestamp(row.LastActivityAt)
		if !ok {
			if created, cOK := parseRexTimestamp(row.CreatedAt); cOK {
				lastAct = created
			} else {
				lastAct = now
			}
		}
		idle := time.Duration(row.IdleTimeoutSec) * time.Second
		if idle > 0 && now.Sub(lastAct) > idle {
			_ = h.fleet.Registry.RevokeRexLease(row.ID, "idle_timeout")
			continue
		}

		targetKey := strings.ToLower(strings.TrimSpace(row.TargetDevice))
		a := &activeRexLease{
			lease:        row,
			conns:        map[net.Conn]struct{}{},
			lastActivity: lastAct,
			expiresAt:    exp,
			idleTimeout:  idle,
			tunnelReady:  make(chan struct{}),
		}
		h.mu.Lock()
		if _, exists := h.leases[row.ID]; exists {
			h.mu.Unlock()
			continue
		}
		h.leases[row.ID] = a
		if h.byTarget[targetKey] == nil {
			h.byTarget[targetKey] = map[string]*activeRexLease{}
		}
		h.byTarget[targetKey][row.ID] = a
		h.mu.Unlock()

		delay := max(exp.Sub(now), 0)
		a.mu.Lock()
		a.timer = time.AfterFunc(delay, func() {
			h.revokeLease(row.ID, "expired", "rex.lease_expired")
		})
		a.mu.Unlock()

		restored++
		if leaseService(row.Service) == vncServiceName {
			if h.hasVNCAgent(row.TargetDevice) {
				toReopen = append(toReopen, a)
			}
		} else if h.fleet.Broker != nil && h.fleet.Broker.IsOnline(row.TargetDevice) {
			toReopen = append(toReopen, a)
		}
	}
	for _, a := range toReopen {
		go func(lease *activeRexLease) {
			_ = h.reopenLeaseTunnel(lease)
		}(a)
	}
	return restored
}

// ReopenTargetLeases re-signals rex_lease_open or vnc_lease_open for active leases
// targeting device and matching service whose tunnel is missing or closed.
func (h *RexHub) ReopenTargetLeases(device, service string) {
	if h == nil {
		return
	}
	targetKey := strings.ToLower(strings.TrimSpace(device))
	if targetKey == "" {
		return
	}
	wantSvc := leaseService(service)
	h.mu.Lock()
	m := h.byTarget[targetKey]
	candidates := make([]*activeRexLease, 0, len(m))
	for _, a := range m {
		if leaseService(a.lease.Service) == wantSvc {
			candidates = append(candidates, a)
		}
	}
	h.mu.Unlock()

	for _, a := range candidates {
		a.mu.Lock()
		need := !a.closed && (a.session == nil || a.session.IsClosed())
		a.mu.Unlock()
		if need {
			go func(lease *activeRexLease) {
				_ = h.reopenLeaseTunnel(lease)
			}(a)
		}
	}
}

func (h *RexHub) reopenLeaseTunnel(a *activeRexLease) error {
	if h == nil || a == nil || h.fleet == nil {
		return errors.New("rex hub unavailable")
	}
	now := h.now()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("rex lease closed")
	}
	if a.session != nil && !a.session.IsClosed() {
		a.mu.Unlock()
		return nil
	}
	if !now.Before(a.expiresAt) {
		a.mu.Unlock()
		return errors.New("rex lease expired")
	}
	if !a.lastReopenSent.IsZero() && now.Sub(a.lastReopenSent) < rexReopenCooldown {
		a.mu.Unlock()
		return nil
	}
	if a.readyClosed {
		a.session = nil
		a.tunnelReady = make(chan struct{})
		a.readyClosed = false
	}
	a.lastReopenSent = now
	lease := a.lease
	expiresAt := a.expiresAt
	a.mu.Unlock()

	svc := leaseService(lease.Service)
	priv, _, err := auth.EnsureIdentityKey(h.fleet.Root)
	if err != nil {
		a.mu.Lock()
		if a.lastReopenSent.Equal(now) {
			a.lastReopenSent = time.Time{}
		}
		a.mu.Unlock()
		return err
	}
	ticket, err := auth.SignRexTicket(priv, auth.RexLeaseTicket{
		LeaseID:        lease.ID,
		Service:        svc,
		TargetDevice:   lease.TargetDevice,
		CallerDevice:   lease.CallerDevice,
		CallerSub:      lease.CallerSub,
		AuthMode:       lease.AuthMode,
		IssuedAt:       now.Unix(),
		ExpiresAt:      expiresAt.Unix(),
		IdleTimeoutSec: lease.IdleTimeoutSec,
	})
	if err != nil {
		a.mu.Lock()
		if a.lastReopenSent.Equal(now) {
			a.lastReopenSent = time.Time{}
		}
		a.mu.Unlock()
		return err
	}
	switch {
	case svc == vncServiceName:
		err = h.sendVNCAgentFrame(lease.TargetDevice, map[string]any{
			"type":             "vnc_lease_open",
			"lease_id":         lease.ID,
			"ticket":           ticket,
			"expires_at":       expiresAt.Unix(),
			"idle_timeout_sec": lease.IdleTimeoutSec,
		})
	case h.fleet.Broker == nil:
		err = errors.New("rex broker unavailable")
	default:
		err = h.fleet.Broker.SendFrame(lease.TargetDevice, agents.NodeFrame{
			Type: "rex_lease_open",
			RexLeaseOpen: &agents.RexLeaseOpenFrame{
				LeaseID:        lease.ID,
				Ticket:         ticket,
				ExpiresAt:      expiresAt.Unix(),
				IdleTimeoutSec: lease.IdleTimeoutSec,
			},
		})
	}
	if err != nil {
		a.mu.Lock()
		if a.lastReopenSent.Equal(now) {
			a.lastReopenSent = time.Time{}
		}
		a.mu.Unlock()
	}
	return err
}
