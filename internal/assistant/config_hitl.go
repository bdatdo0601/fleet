package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

// HITLDomainPolicy configures per-domain and per-risk HITL rules.
type HITLDomainPolicy struct {
	Domains map[string]string `json:"domains,omitempty"`
	Risks   map[string]string `json:"risks,omitempty"`
	Notes   string            `json:"notes,omitempty"`
}

// HITLPolicyConfig configures unified per-domain and per-channel HITL authorization policy.
type HITLPolicyConfig struct {
	DefaultGrantDuration string                      `json:"default_grant_duration,omitempty"`
	DefaultPolicy        HITLDomainPolicy            `json:"default_policy,omitzero"`
	ChannelPolicies      map[string]HITLDomainPolicy `json:"channel_policies,omitempty"`
	Scorecard            HITLScorecardConfig         `json:"scorecard,omitzero"`
}

// DefaultHITLPolicyConfig returns baseline unified HITL settings.
func DefaultHITLPolicyConfig() HITLPolicyConfig {
	return HITLPolicyConfig{
		DefaultGrantDuration: "ttl_30m",
		Scorecard:            DefaultHITLScorecardConfig(),
	}
}

func isValidHITLDomain(domain string) bool {
	switch domain {
	case "vault", "sandbox", "agents", "external_mcp", "config_tools", "host":
		return true
	default:
		return false
	}
}

func isValidHITLMode(mode string) bool {
	switch mode {
	case "ask", "auto", "deny":
		return true
	default:
		return false
	}
}

func isValidHITLGrantDuration(mode string) bool {
	switch mode {
	case "ttl_15m", "ttl_30m", "ttl_2h", "topic", "session":
		return true
	default:
		return false
	}
}

func normalizeHITLStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		ck := strings.ToLower(strings.TrimSpace(k))
		cv := strings.ToLower(strings.TrimSpace(v))
		if ck != "" && cv != "" {
			out[ck] = cv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeHITLDomainPolicy(p HITLDomainPolicy) HITLDomainPolicy {
	return HITLDomainPolicy{
		Domains: normalizeHITLStringMap(p.Domains),
		Risks:   normalizeHITLStringMap(p.Risks),
		Notes:   strings.TrimSpace(p.Notes),
	}
}

func normalizeHITLPolicyConfig(h HITLPolicyConfig) HITLPolicyConfig {
	dur := strings.ToLower(strings.TrimSpace(h.DefaultGrantDuration))
	h.DefaultGrantDuration = cmp.Or(dur, "ttl_30m")
	h.DefaultPolicy = normalizeHITLDomainPolicy(h.DefaultPolicy)
	h.Scorecard = NormalizeHITLScorecardConfig(h.Scorecard)
	if len(h.ChannelPolicies) > 0 {
		clean := make(map[string]HITLDomainPolicy, len(h.ChannelPolicies))
		for k, pol := range h.ChannelPolicies {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			np := normalizeHITLDomainPolicy(pol)
			if len(np.Domains) == 0 && len(np.Risks) == 0 && np.Notes == "" {
				continue
			}
			clean[ck] = np
		}
		if len(clean) == 0 {
			h.ChannelPolicies = nil
		} else {
			h.ChannelPolicies = clean
		}
	}
	return h
}

func copyHITLDomainPolicy(p HITLDomainPolicy) HITLDomainPolicy {
	out := normalizeHITLDomainPolicy(p)
	if len(out.Domains) > 0 {
		out.Domains = maps.Clone(out.Domains)
	}
	if len(out.Risks) > 0 {
		out.Risks = maps.Clone(out.Risks)
	}
	return out
}

func copyHITLPolicyConfig(h HITLPolicyConfig) HITLPolicyConfig {
	out := normalizeHITLPolicyConfig(h)
	out.DefaultPolicy = copyHITLDomainPolicy(out.DefaultPolicy)
	out.Scorecard = CopyHITLScorecardConfig(out.Scorecard)
	if len(out.ChannelPolicies) > 0 {
		cp := make(map[string]HITLDomainPolicy, len(out.ChannelPolicies))
		for k, pol := range out.ChannelPolicies {
			cp[k] = copyHITLDomainPolicy(pol)
		}
		out.ChannelPolicies = cp
	}
	return out
}

func validateHITLDomainPolicy(prefix string, p HITLDomainPolicy) error {
	for dom, mode := range p.Domains {
		if !isValidHITLDomain(dom) {
			return newErr(fmt.Sprintf("%s.domains[%q] is not a valid HITL domain (expected vault, sandbox, agents, external_mcp, config_tools, or host)", prefix, dom), http.StatusBadRequest)
		}
		if !isValidHITLMode(mode) {
			return newErr(fmt.Sprintf("%s.domains[%q] invalid mode %q (expected ask, auto, or deny)", prefix, dom, mode), http.StatusBadRequest)
		}
	}
	for risk, mode := range p.Risks {
		if !isValidHITLMode(mode) {
			return newErr(fmt.Sprintf("%s.risks[%q] invalid mode %q (expected ask, auto, or deny)", prefix, risk, mode), http.StatusBadRequest)
		}
	}
	return nil
}

// ValidateHITLPolicyConfig validates unified HITL policy settings.
func ValidateHITLPolicyConfig(h HITLPolicyConfig) error {
	h = normalizeHITLPolicyConfig(h)
	if !isValidHITLGrantDuration(h.DefaultGrantDuration) {
		return newErr(fmt.Sprintf("hitl.default_grant_duration %q must be ttl_15m, ttl_30m, ttl_2h, topic, or session", h.DefaultGrantDuration), http.StatusBadRequest)
	}
	if err := validateHITLDomainPolicy("hitl.default_policy", h.DefaultPolicy); err != nil {
		return err
	}
	for chID, pol := range h.ChannelPolicies {
		if err := validateHITLDomainPolicy(fmt.Sprintf("hitl.channel_policies[%q]", chID), pol); err != nil {
			return err
		}
	}
	return ValidateHITLScorecardConfig(h.Scorecard)
}
