package core

import (
	"slices"
	"strings"
	"time"
)

// Trust tier identifiers returned by EvaluateRexTrust.
const (
	RexTierDenied         = "denied"
	RexTierBreakGlass     = "break_glass"
	RexTierStandard       = "standard"
	RexTierTrustedWorkday = "trusted_workday"
)

const (
	rexFreshPasskeyWindow = 15 * time.Minute
	rexBreakGlassMaxTTL   = 15 * time.Minute
	rexLighthouseMaxTTL   = 30 * time.Minute
	rexBreakGlassIdle     = 10 * time.Minute
	rexStandardMaxTTL     = 2 * time.Hour
	rexStandardIdle       = 30 * time.Minute
	rexTrustedMaxTTL      = 12 * time.Hour
	rexTrustedIdle        = 60 * time.Minute
)

// RexTrustInput captures Hub-observable signals for adaptive Rex lease scoring.
type RexTrustInput struct {
	HasHumanIdentity bool
	AMR              []string
	ACR              string
	AuthTime         time.Time
	Now              time.Time

	CallerGroup          string
	CallerRevoked        bool
	CallerVersionCurrent bool
	CallerOutdated       bool

	HomeLAN          bool
	ConfirmedRoaming bool

	RecentOIDCSession bool

	TargetIsLighthouse bool
	TargetHealthy      bool
	TargetPolicyOK     bool
	TargetMaxTTL       time.Duration
	TargetMaxIdle      time.Duration

	RecentFailedAuthCount int
	DeviceRevokedRecent   bool
}

// RexTrustResult contains the deterministic trust score, tier, ceilings, and audit factors.
type RexTrustResult struct {
	Score               int           `json:"score"`
	Tier                string        `json:"tier"`
	Allowed             bool          `json:"allowed"`
	MaxTTL              time.Duration `json:"-"`
	MaxTTLSeconds       int           `json:"max_ttl_sec"`
	MaxTTLMinutes       int           `json:"max_ttl_minutes"`
	IdleTimeout         time.Duration `json:"-"`
	IdleTimeoutSeconds  int           `json:"idle_timeout_sec"`
	IdleTimeoutMinutes  int           `json:"idle_timeout_minutes"`
	RequireFreshAuthSec int           `json:"require_fresh_auth_sec,omitempty"`
	RequirePromptLogin  bool          `json:"require_prompt_login,omitempty"`
	Factors             []string      `json:"factors"`
}

// PasskeyVerified reports whether the caller's OIDC claims prove a Passkey/WebAuthn check or fresh auth_time.
func PasskeyVerified(amr []string, acr string, authTime, now time.Time) bool {
	for _, m := range amr {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "webauthn", "hwk", "fido", "passkey":
			return true
		}
	}
	if strings.TrimSpace(acr) != "" {
		return true
	}
	if !authTime.IsZero() {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		age := now.Sub(authTime)
		if age >= -time.Minute && age <= rexFreshPasskeyWindow {
			return true
		}
	}
	return false
}

// EvaluateRexTrust computes the fixed deterministic posture score and lease ceilings (design Section 6.1-6.2).
func EvaluateRexTrust(in RexTrustInput) RexTrustResult {
	if !in.HasHumanIdentity {
		return RexTrustResult{
			Score:   0,
			Tier:    RexTierDenied,
			Allowed: false,
			Factors: []string{"denied:no_human_identity"},
		}
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	score, factors := computeRexTrustScore(in, now)
	res := RexTrustResult{
		Score:   score,
		Allowed: true,
		Factors: slices.Clone(factors),
	}
	applyRexTrustTier(&res, in)
	return res
}

func computeRexTrustScore(in RexTrustInput, now time.Time) (int, []string) {
	score := 0
	factors := make([]string, 0, 8)
	if PasskeyVerified(in.AMR, in.ACR, in.AuthTime, now) {
		score += 25
		factors = append(factors, "+25:passkey_verified")
	}
	if !in.CallerRevoked && in.CallerVersionCurrent && !in.CallerOutdated {
		score += 20
		factors = append(factors, "+20:versions_current")
	}
	switch strings.ToLower(strings.TrimSpace(in.CallerGroup)) {
	case "mobile-admin":
		score += 20
		factors = append(factors, "+20:caller_mobile_admin")
	case "workstation", "admin", "lighthouse":
		score += 15
		factors = append(factors, "+15:caller_workstation")
	}
	if in.HomeLAN {
		score += 15
		factors = append(factors, "+15:home_lan")
	}
	if in.RecentOIDCSession {
		score += 10
		factors = append(factors, "+10:recent_oidc_session")
	}
	if in.TargetHealthy && in.TargetPolicyOK {
		score += 10
		factors = append(factors, "+10:target_healthy")
	}
	if in.ConfirmedRoaming {
		score -= 10
		factors = append(factors, "-10:confirmed_roaming")
	}
	if penalty := rexPenaltyReasons(in); len(penalty) > 0 {
		score -= 50
		factors = append(factors, "-50:penalty("+strings.Join(penalty, ",")+")")
	}
	return max(0, min(100, score)), factors
}

func rexPenaltyReasons(in RexTrustInput) []string {
	var reasons []string
	if in.RecentFailedAuthCount >= 3 {
		reasons = append(reasons, "failed_auth")
	}
	if in.DeviceRevokedRecent {
		reasons = append(reasons, "recent_revocation")
	}
	if in.CallerOutdated {
		reasons = append(reasons, "outdated_binary")
	}
	return reasons
}

func applyRexTrustTier(res *RexTrustResult, in RexTrustInput) {
	switch {
	case in.TargetIsLighthouse || res.Score < 60:
		res.Tier = RexTierBreakGlass
		res.MaxTTL = rexBreakGlassMaxTTL
		if in.TargetIsLighthouse && in.TargetMaxTTL > 0 {
			res.MaxTTL = min(min(rexLighthouseMaxTTL, in.TargetMaxTTL), rexBreakGlassMaxTTL)
		}
		res.IdleTimeout = rexBreakGlassIdle
		res.RequireFreshAuthSec = 120
		res.RequirePromptLogin = true
		if in.TargetIsLighthouse {
			res.Factors = append(res.Factors, "cap:lighthouse_break_glass")
		}
	case res.Score >= 85:
		res.Tier = RexTierTrustedWorkday
		res.MaxTTL = rexTrustedMaxTTL
		res.IdleTimeout = rexTrustedIdle
	default:
		res.Tier = RexTierStandard
		res.MaxTTL = rexStandardMaxTTL
		res.IdleTimeout = rexStandardIdle
		res.RequireFreshAuthSec = 900
	}
	if in.TargetMaxTTL > 0 && in.TargetMaxTTL < res.MaxTTL {
		res.MaxTTL = in.TargetMaxTTL
		res.Factors = append(res.Factors, "cap:target_policy_ttl")
	}
	if in.TargetMaxIdle > 0 && in.TargetMaxIdle < res.IdleTimeout {
		res.IdleTimeout = in.TargetMaxIdle
		res.Factors = append(res.Factors, "cap:target_policy_idle")
	}
	if res.IdleTimeout > res.MaxTTL {
		res.IdleTimeout = res.MaxTTL
	}
	res.MaxTTLSeconds = int(res.MaxTTL / time.Second)
	res.MaxTTLMinutes = int(res.MaxTTL / time.Minute)
	res.IdleTimeoutSeconds = int(res.IdleTimeout / time.Second)
	res.IdleTimeoutMinutes = int(res.IdleTimeout / time.Minute)
}
