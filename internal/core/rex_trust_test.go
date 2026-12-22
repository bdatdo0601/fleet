package core

import (
	"testing"
	"time"
)

func TestEvaluateRexTrust(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)

	base := RexTrustInput{
		HasHumanIdentity:     true,
		AMR:                  []string{"webauthn"},
		AuthTime:             now.Add(-2 * time.Minute),
		Now:                  now,
		CallerVersionCurrent: true,
		HomeLAN:              true,
		RecentOIDCSession:    true,
		TargetHealthy:        true,
		TargetPolicyOK:       true,
	}

	t.Run("no_human_denied", func(t *testing.T) {
		in := base
		in.HasHumanIdentity = false
		got := EvaluateRexTrust(in)
		if got.Allowed || got.Score != 0 || got.Tier != RexTierDenied || got.MaxTTL != 0 || got.IdleTimeout != 0 {
			t.Fatalf("expected denied score=0, got %+v", got)
		}
	})

	t.Run("home_mobile_admin_100", func(t *testing.T) {
		in := base
		in.CallerGroup = "mobile-admin"
		got := EvaluateRexTrust(in)
		if !got.Allowed || got.Score != 100 || got.Tier != RexTierTrustedWorkday {
			t.Fatalf("expected score=100 trusted_workday, got %+v", got)
		}
		if got.MaxTTL != 12*time.Hour || got.IdleTimeout != 60*time.Minute {
			t.Fatalf("unexpected limits: max=%s idle=%s", got.MaxTTL, got.IdleTimeout)
		}
	})

	t.Run("home_workstation_95", func(t *testing.T) {
		in := base
		in.CallerGroup = "workstation"
		got := EvaluateRexTrust(in)
		if !got.Allowed || got.Score != 95 || got.Tier != RexTierTrustedWorkday {
			t.Fatalf("expected score=95 trusted_workday, got %+v", got)
		}
	})

	t.Run("roaming_mobile_admin_75", func(t *testing.T) {
		in := base
		in.CallerGroup = "mobile-admin"
		in.HomeLAN = false
		in.ConfirmedRoaming = true
		got := EvaluateRexTrust(in)
		if !got.Allowed || got.Score != 75 || got.Tier != RexTierStandard {
			t.Fatalf("expected score=75 standard, got %+v", got)
		}
		if got.MaxTTL != 2*time.Hour || got.IdleTimeout != 30*time.Minute || got.RequireFreshAuthSec != 900 {
			t.Fatalf("unexpected limits: %+v", got)
		}
	})

	t.Run("roaming_workstation_70", func(t *testing.T) {
		in := base
		in.CallerGroup = "workstation"
		in.HomeLAN = false
		in.ConfirmedRoaming = true
		got := EvaluateRexTrust(in)
		if !got.Allowed || got.Score != 70 || got.Tier != RexTierStandard {
			t.Fatalf("expected score=70 standard, got %+v", got)
		}
	})

	t.Run("penalty_50_forces_break_glass", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			mod  func(*RexTrustInput)
		}{
			{"failed_auth", func(i *RexTrustInput) { i.RecentFailedAuthCount = 3 }},
			{"revoked_recent", func(i *RexTrustInput) { i.DeviceRevokedRecent = true }},
			{"outdated", func(i *RexTrustInput) { i.CallerOutdated = true }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				in := base
				in.CallerGroup = "mobile-admin"
				tc.mod(&in)
				got := EvaluateRexTrust(in)
				if got.Score >= 60 || got.Tier != RexTierBreakGlass || !got.RequirePromptLogin || got.RequireFreshAuthSec != 120 {
					t.Fatalf("expected break_glass <60, got %+v", got)
				}
				if got.MaxTTL != 15*time.Minute || got.IdleTimeout != 10*time.Minute {
					t.Fatalf("unexpected break_glass limits: %+v", got)
				}
			})
		}
	})

	t.Run("lighthouse_capped_break_glass", func(t *testing.T) {
		in := base
		in.CallerGroup = "mobile-admin"
		in.TargetIsLighthouse = true
		in.TargetMaxTTL = 30 * time.Minute
		in.TargetMaxIdle = 5 * time.Minute
		got := EvaluateRexTrust(in)
		if got.Score != 100 || got.Tier != RexTierBreakGlass || !got.RequirePromptLogin {
			t.Fatalf("expected lighthouse break_glass, got %+v", got)
		}
		if got.MaxTTL > 30*time.Minute || got.MaxTTL != 15*time.Minute || got.IdleTimeout != 5*time.Minute {
			t.Fatalf("unexpected lighthouse caps: max=%s idle=%s", got.MaxTTL, got.IdleTimeout)
		}
	})

	t.Run("target_policy_clamps_ttl_and_idle", func(t *testing.T) {
		in := base
		in.CallerGroup = "mobile-admin"
		in.TargetMaxTTL = 45 * time.Minute
		in.TargetMaxIdle = 12 * time.Minute
		got := EvaluateRexTrust(in)
		if got.MaxTTL != 45*time.Minute || got.IdleTimeout != 12*time.Minute {
			t.Fatalf("expected clamped 45m/12m, got max=%s idle=%s", got.MaxTTL, got.IdleTimeout)
		}
	})

	t.Run("passkey_signals_optional_acr_and_fresh_auth_time", func(t *testing.T) {
		if !PasskeyVerified(nil, "", now.Add(-10*time.Minute), now) {
			t.Fatal("expected fresh auth_time to verify passkey")
		}
		if !PasskeyVerified(nil, "urn:example:acr", time.Time{}, now) {
			t.Fatal("expected optional acr to verify passkey")
		}
		if PasskeyVerified([]string{"pwd"}, "", now.Add(-20*time.Minute), now) {
			t.Fatal("expected stale pwd without acr to fail passkey check")
		}
	})
}
