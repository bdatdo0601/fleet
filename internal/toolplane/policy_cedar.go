package toolplane

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/cedar-policy/cedar-go"
)

// DefaultCedarFloor is the minimal blank-slate safety floor compiled before pack defaults and admin policies.
const DefaultCedarFloor = `
// 1. Hard wall: work-profile devices never discover or invoke personal-ceiling packs.
forbid (
  principal is Fleet::Session,
  action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"],
  resource
) when {
  principal.profile == "work" && resource.profile_ceiling == "personal"
};

// 2. Hard wall: untrusted turns cannot edit policy/accounts or auto-approve mutations.
forbid (
  principal is Fleet::Assistant,
  action in [Fleet::Action::"invoke", Fleet::Action::"invoke_auto"],
  resource
) when {
  principal.trust_tier == "untrusted" &&
  (resource.pack == "fleet-policy" || resource.pack == "fleet-1password" || resource.pack == "fleet-pack-admin")
};

forbid (
  principal is Fleet::Assistant,
  action == Fleet::Action::"invoke_auto",
  resource
) when {
  principal.trust_tier == "untrusted" && resource.effect == "mutation"
};

forbid (
  principal is Fleet::Assistant,
  action == Fleet::Action::"code_exec",
  resource
) when {
  principal.trust_tier == "untrusted"
};

// 3. Admins can discover, invoke, and run Code Mode freely.
permit (
  principal is Fleet::Admin,
  action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto", Fleet::Action::"code_exec"],
  resource
);

// 4. Trusted Assistants can discover all packs, run queries automatically, and run Code Mode.
permit (
  principal is Fleet::Assistant,
  action in [Fleet::Action::"discover", Fleet::Action::"code_exec"],
  resource
);

permit (
  principal is Fleet::Assistant,
  action in [Fleet::Action::"invoke", Fleet::Action::"invoke_auto"],
  resource
) when {
  resource.effect == "query" &&
  !(resource.pack == "fleet-1password" && principal.trust_tier == "untrusted")
};

permit (
  principal is Fleet::Assistant,
  action == Fleet::Action::"invoke",
  resource
) when {
  principal.trust_tier == "trusted" && resource.effect == "mutation"
};

// Trusted Assistants may invoke policy/grant tools directly so tightening applies immediately;
// relaxations are intercepted by the handler and require Web-only HITL approval.
permit (
  principal is Fleet::Assistant,
  action == Fleet::Action::"invoke_auto",
  resource
) when {
  principal.trust_tier == "trusted" &&
  (resource == Fleet::Tool::"policy.upsert" ||
   resource == Fleet::Tool::"policy.remove" ||
   resource == Fleet::Tool::"grant.upsert" ||
   resource == Fleet::Tool::"grant.revoke")
};

// 5. Sessions can discover and invoke packs matching exposure rules; mutations require ASK unless permitted.
permit (
  principal is Fleet::Session,
  action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"code_exec"],
  resource
) when {
  !(resource.pack == "fleet-policy" || resource.pack == "fleet-1password" || resource.pack == "fleet-pack-admin" || resource.pack == "fleet-vault")
};

permit (
  principal is Fleet::Session,
  action == Fleet::Action::"invoke_auto",
  resource
) when {
  resource.effect == "query" &&
  !(resource.pack == "fleet-policy" || resource.pack == "fleet-1password" || resource.pack == "fleet-pack-admin" || resource.pack == "fleet-vault")
};
`

// PolicyEngine compiles default floor, pack exposure rules, Session Grants, and custom admin Cedar policies.
type PolicyEngine struct {
	mu          sync.RWMutex
	ps          *cedar.PolicySet
	policyIDs   map[cedar.PolicyID]string
	compileErrs []string
}

// NewPolicyEngine builds an empty PolicyEngine initialized with DefaultCedarFloor.
func NewPolicyEngine() *PolicyEngine {
	pe := &PolicyEngine{policyIDs: make(map[cedar.PolicyID]string)}
	_ = pe.Rebuild(nil, nil, nil)
	return pe
}

// ValidateCedar checks whether raw Cedar syntax compiles cleanly.
func ValidateCedar(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return newErr(400, "invalid_policy", "cedar policy text is required")
	}
	if _, err := cedar.NewPolicySetFromBytes("policy.cedar", []byte(raw)); err != nil {
		return newErr(400, "invalid_policy", "cedar syntax error: "+err.Error())
	}
	return nil
}

// Rebuild recompiles the entire PolicySet from floor + pack rules + session grants + custom policies.
func (pe *PolicyEngine) Rebuild(packs []Pack, grants []SessionGrant, rules []PolicyRule) error {
	combined := cedar.NewPolicySet()
	idLabels := make(map[cedar.PolicyID]string)
	var errs []string

	addChunk := func(label, src string) {
		ps, err := cedar.NewPolicySetFromBytes(label, []byte(src))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", label, err))
			return
		}
		i := 0
		for _, pol := range ps.All() {
			pid := cedar.PolicyID(fmt.Sprintf("%s#%d", label, i))
			i++
			combined.Add(pid, pol)
			idLabels[pid] = label
		}
	}

	addChunk("floor", DefaultCedarFloor)
	for _, pk := range packs {
		if src := compilePackCedar(pk); src != "" {
			addChunk("pack:"+pk.Slug, src)
		}
	}
	for _, g := range grants {
		if g.Revoked {
			addChunk("grant-revoked:"+g.ID, compileRevokedGrantCedar(g.ID))
			continue
		}
		if src := compileGrantCedar(g); src != "" {
			addChunk("grant:"+g.ID, src)
		}
	}
	for _, r := range rules {
		if !r.Enabled || strings.TrimSpace(r.Cedar) == "" {
			continue
		}
		addChunk("rule:"+r.ID, r.Cedar)
	}

	pe.mu.Lock()
	pe.ps = combined
	pe.policyIDs = idLabels
	pe.compileErrs = errs
	pe.mu.Unlock()
	if len(errs) > 0 {
		return newErr(400, "policy_compile_error", strings.Join(errs, "; "))
	}
	return nil
}

func cedarQuote(s string) string { return strconv.Quote(s) }

func compilePackCedar(pk Pack) string {
	var b strings.Builder
	// Tag selectors for Sessions
	for _, reqTag := range pk.Exposure.Tags.All {
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { resource.pack == %s && !principal.tags.contains(%s) };`+"\n",
			cedarQuote(pk.Slug), cedarQuote(reqTag))
	}
	if len(pk.Exposure.Tags.Any) > 0 {
		checks := make([]string, 0, len(pk.Exposure.Tags.Any))
		for _, t := range pk.Exposure.Tags.Any {
			checks = append(checks, fmt.Sprintf("principal.tags.contains(%s)", cedarQuote(t)))
		}
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { resource.pack == %s && !(%s) };`+"\n",
			cedarQuote(pk.Slug), strings.Join(checks, " || "))
	}
	for _, notTag := range pk.Exposure.Tags.Not {
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { resource.pack == %s && principal.tags.contains(%s) };`+"\n",
			cedarQuote(pk.Slug), cedarQuote(notTag))
	}
	// Approval defaults
	switch strings.ToLower(strings.TrimSpace(pk.Approval.Default)) {
	case "always":
		fmt.Fprintf(&b, `forbid (principal, action == Fleet::Action::"invoke_auto", resource) when { !(principal is Fleet::Admin) && resource.pack == %s };`+"\n",
			cedarQuote(pk.Slug))
	case "never":
		fmt.Fprintf(&b, `permit (principal, action == Fleet::Action::"invoke_auto", resource) when { resource.pack == %s && principal.trust_tier != "untrusted" };`+"\n",
			cedarQuote(pk.Slug))
	}
	for _, tool := range pk.Approval.RequireApprovalTools {
		toolID := tool
		if !strings.Contains(toolID, ".") {
			toolID = pk.Slug + "." + toolID
		}
		fmt.Fprintf(&b, `forbid (principal, action == Fleet::Action::"invoke_auto", resource == Fleet::Tool::%s) unless { principal is Fleet::Admin };`+"\n",
			cedarQuote(toolID))
	}
	return b.String()
}

func compileRevokedGrantCedar(id string) string {
	return fmt.Sprintf(
		`forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto", Fleet::Action::"code_exec"], resource) when { principal.grant == %s };`+"\n",
		cedarQuote(id),
	)
}

func compileGrantCedar(g SessionGrant) string {
	var b strings.Builder
	if !g.AllowCodeExec {
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action == Fleet::Action::"code_exec", resource) when { principal.grant == %s };`+"\n",
			cedarQuote(g.ID))
	}
	if len(g.Packs) > 0 {
		checks := make([]string, 0, len(g.Packs))
		for _, p := range g.Packs {
			checks = append(checks, fmt.Sprintf("resource.pack == %s", cedarQuote(p)))
		}
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { principal.grant == %s && !(%s) };`+"\n",
			cedarQuote(g.ID), strings.Join(checks, " || "))
	}
	if len(g.Effects) > 0 && !slices.Contains(g.Effects, "mutation") {
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { principal.grant == %s && resource.effect == "mutation" };`+"\n",
			cedarQuote(g.ID))
	}
	if len(g.ToolsAllow) > 0 {
		checks := make([]string, 0, len(g.ToolsAllow))
		for _, t := range g.ToolsAllow {
			checks = append(checks, fmt.Sprintf("resource == Fleet::Tool::%s", cedarQuote(t)))
		}
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource) when { principal.grant == %s && !(%s) };`+"\n",
			cedarQuote(g.ID), strings.Join(checks, " || "))
	}
	for _, d := range g.ToolsDeny {
		fmt.Fprintf(&b, `forbid (principal is Fleet::Session, action in [Fleet::Action::"discover", Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource == Fleet::Tool::%s) when { principal.grant == %s };`+"\n",
			cedarQuote(d), cedarQuote(g.ID))
	}
	return b.String()
}

func toCedarValue(v any) cedar.Value {
	switch x := v.(type) {
	case nil:
		return cedar.String("")
	case string:
		return cedar.String(x)
	case bool:
		return cedar.Boolean(x)
	case int:
		return cedar.Long(x)
	case int64:
		return cedar.Long(x)
	case float64:
		return cedar.Long(int64(x))
	case []string:
		elems := make([]cedar.Value, 0, len(x))
		for _, s := range x {
			elems = append(elems, cedar.String(s))
		}
		return cedar.NewSet(elems...)
	case []any:
		elems := make([]cedar.Value, 0, len(x))
		for _, item := range x {
			elems = append(elems, toCedarValue(item))
		}
		return cedar.NewSet(elems...)
	case map[string]any:
		rec := make(cedar.RecordMap, len(x))
		for k, val := range x {
			rec[cedar.String(k)] = toCedarValue(val)
		}
		return cedar.NewRecord(rec)
	default:
		return cedar.String(fmt.Sprint(v))
	}
}

func buildEntitiesAndRequest(p Principal, action string, pack Pack, tool ToolDef, args, targetDev map[string]any) (cedar.EntityMap, cedar.Request) {
	pType, pID := p.EntityUID()
	pUID := cedar.NewEntityUID(cedar.EntityType(pType), cedar.String(pID))
	tagVals := make([]cedar.Value, 0, len(p.Tags))
	for _, t := range p.Tags {
		tagVals = append(tagVals, cedar.String(strings.ToLower(t)))
	}
	trust := p.TrustTier
	if trust == "" {
		trust = "trusted"
	}
	pAttrs := cedar.NewRecord(cedar.RecordMap{
		"device":     cedar.String(p.Device),
		"group":      cedar.String(p.Group),
		"profile":    cedar.String(p.Profile),
		"repo":       cedar.String(p.Repo),
		"harness":    cedar.String(p.Harness),
		"grant":      cedar.String(p.Grant),
		"channel":    cedar.String(p.Channel),
		"trust_tier": cedar.String(trust),
		"source":     cedar.String(p.Source),
		"tags":       cedar.NewSet(tagVals...),
	})

	packUID := cedar.NewEntityUID("Fleet::Pack", cedar.String(pack.Slug))
	profCeil := pack.Exposure.Profile
	if profCeil == "" {
		profCeil = "personal"
	}
	effect := string(tool.Effect)
	if effect == "" {
		effect = string(EffectQuery)
	}
	rID := tool.ID
	rType := cedar.EntityType("Fleet::Tool")
	if rID == "" {
		rID = pack.Slug
		rType = cedar.EntityType("Fleet::Pack")
	}
	rUID := cedar.NewEntityUID(rType, cedar.String(rID))
	rAttrs := cedar.NewRecord(cedar.RecordMap{
		"pack":            cedar.String(pack.Slug),
		"runtime":         cedar.String(string(pack.Runtime)),
		"profile_ceiling": cedar.String(profCeil),
		"effect":          cedar.String(effect),
		"destructive":     cedar.Boolean(tool.Destructive),
		"internet":        cedar.Boolean(tool.Internet),
	})

	entities := cedar.EntityMap{
		pUID:    {UID: pUID, Attributes: pAttrs},
		packUID: {UID: packUID, Attributes: rAttrs},
	}
	if rType == "Fleet::Tool" {
		entities[rUID] = cedar.Entity{UID: rUID, Parents: cedar.NewEntityUIDSet(packUID), Attributes: rAttrs}
	}

	ctxMap := cedar.RecordMap{
		"args": toCedarValue(args),
	}
	if len(targetDev) > 0 {
		ctxMap["target_device"] = toCedarValue(targetDev)
	}
	req := cedar.Request{
		Principal: pUID,
		Action:    cedar.NewEntityUID("Fleet::Action", cedar.String(action)),
		Resource:  rUID,
		Context:   cedar.NewRecord(ctxMap),
	}
	return entities, req
}

func (pe *PolicyEngine) authorize(p Principal, action string, pack Pack, tool ToolDef, args, targetDev map[string]any) (bool, []string) {
	pe.mu.RLock()
	ps := pe.ps
	labels := pe.policyIDs
	pe.mu.RUnlock()
	if ps == nil {
		return false, []string{"no_policy_set"}
	}
	entities, req := buildEntitiesAndRequest(p, action, pack, tool, args, targetDev)
	dec, diag := cedar.Authorize(ps, entities, req)
	var matched []string
	for _, r := range diag.Reasons {
		if lbl, ok := labels[r.PolicyID]; ok && !slices.Contains(matched, lbl) {
			matched = append(matched, lbl)
		}
	}
	return dec == cedar.Allow, matched
}

// CanDiscover reports whether principal may discover the given pack/tool.
func (pe *PolicyEngine) CanDiscover(p Principal, pack Pack, tool ToolDef) bool {
	ok, _ := pe.authorize(p, "discover", pack, tool, nil, nil)
	return ok
}

// Evaluate computes the three-way ALLOW / ASK / DENY decision for an invocation.
func (pe *PolicyEngine) Evaluate(p Principal, pack Pack, tool ToolDef, args, targetDev map[string]any) PolicyDecision {
	allowInvoke, invReasons := pe.authorize(p, "invoke", pack, tool, args, targetDev)
	if !allowInvoke {
		return PolicyDecision{
			Decision:        DecisionDeny,
			MatchedPolicies: invReasons,
			Reason:          "denied by Cedar invoke policy",
		}
	}
	allowAuto, autoReasons := pe.authorize(p, "invoke_auto", pack, tool, args, targetDev)
	reasons := slices.Concat(invReasons, autoReasons)
	if allowAuto {
		return PolicyDecision{
			Decision:        DecisionAllow,
			MatchedPolicies: reasons,
			Reason:          "allowed automatically by Cedar policy",
		}
	}
	webOnly := pack.Slug == "fleet-policy" || pack.Slug == "fleet-1password" || pack.Slug == "fleet-pack-admin"
	return PolicyDecision{
		Decision:        DecisionAsk,
		MatchedPolicies: reasons,
		Reason:          "approval required by Cedar policy",
		WebOnly:         webOnly,
	}
}

// CanCodeExec reports whether principal is permitted to execute Code Mode scripts.
func (pe *PolicyEngine) CanCodeExec(p Principal) bool {
	ok, _ := pe.authorize(p, "code_exec", Pack{Slug: "codemode", Runtime: RuntimeBuiltin, Exposure: ExposureSpec{Profile: "any"}}, ToolDef{ID: "codemode.exec", Pack: "codemode", Effect: EffectMutation}, nil, nil)
	return ok
}

// IsPureForbidCedar reports whether raw compiles as a non-empty Cedar policy set containing only forbid rules.
func IsPureForbidCedar(raw string) bool {
	ps, err := cedar.NewPolicySetFromBytes("policy.cedar", []byte(raw))
	if err != nil {
		return false
	}
	count := 0
	for _, pol := range ps.All() {
		count++
		if pol.Effect() != cedar.Forbid {
			return false
		}
	}
	return count > 0
}

// IsRelaxation reports whether creating or modifying a Cedar rule could widen permissions.
// Only creating a new pure-forbid policy (or leaving an existing policy text unchanged) is non-relaxing.
func IsRelaxation(oldCedar, newCedar string) bool {
	if strings.TrimSpace(oldCedar) == "" {
		return !IsPureForbidCedar(newCedar)
	}
	return strings.TrimSpace(oldCedar) != strings.TrimSpace(newCedar)
}
