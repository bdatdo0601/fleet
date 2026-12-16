package assistant

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
)

// OwnerCapabilities defines which control-plane and host RPCs `fleet serve` exposes to `fleet-assistant`.
type OwnerCapabilities struct {
	AgentsRead    bool `json:"agents_read"`
	AgentsControl bool `json:"agents_control"`
	MemoryRead    bool `json:"memory_read"`
	MemoryWrite   bool `json:"memory_write"`
	OPResolve     bool `json:"op_resolve"`
	OwnerHostExec bool `json:"owner_host_exec"`
	OwnerHostACL  bool `json:"owner_host_acl"`
}

// DefaultOwnerCapabilities enables standard Fleet capabilities, including owner_host_exec (each host_exec call still needs
// a once-only HITL approval and a signed approval ticket).
func DefaultOwnerCapabilities() OwnerCapabilities {
	return OwnerCapabilities{
		AgentsRead:    true,
		AgentsControl: true,
		MemoryRead:    true,
		MemoryWrite:   true,
		OPResolve:     true,
		OwnerHostExec: true,
		OwnerHostACL:  true,
	}
}

// POSIXPathGrant records an owner-approved macOS POSIX ACL grant for `fleet-assistant`.
type POSIXPathGrant struct {
	Path      string `json:"path"`
	Mode      string `json:"mode"`
	Reason    string `json:"reason,omitempty"`
	GrantedAt string `json:"granted_at,omitempty"`
	GrantedBy string `json:"granted_by,omitempty"`
}

// EventTrustRule configures deterministic trust classification for events in `events.db`.
type EventTrustRule struct {
	Source    string `json:"source"`
	Type      string `json:"type"`
	Actor     string `json:"actor,omitempty"`
	Trust     string `json:"trust"`
	Note      string `json:"note,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// UntrustedEventRef identifies an untrusted event source/type (plus actor, event_id, and trust_source)
// that caused an assistant turn to run in untrusted mode.
type UntrustedEventRef struct {
	EventID     int64  `json:"event_id,omitempty"`
	Source      string `json:"source"`
	Type        string `json:"type"`
	Actor       string `json:"actor,omitempty"`
	TrustSource string `json:"trust_source,omitempty"`
}

const maxUntrustedEventRefs = 10

// NormalizeUntrustedEventRefs trims, lowercases Source/Type, deduplicates, and caps UntrustedEventRef slices.
func NormalizeUntrustedEventRefs(in []UntrustedEventRef) []UntrustedEventRef {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]int, len(in))
	out := make([]UntrustedEventRef, 0, min(len(in), maxUntrustedEventRefs))
	for _, r := range in {
		src := strings.ToLower(strings.TrimSpace(r.Source))
		typ := strings.ToLower(strings.TrimSpace(r.Type))
		act := strings.TrimSpace(r.Actor)
		tsrc := strings.TrimSpace(r.TrustSource)
		if src == "" || typ == "" {
			continue
		}
		key := src + "\x00" + typ + "\x00" + strings.ToLower(act)
		if idx, ok := seen[key]; ok {
			if out[idx].EventID == 0 && r.EventID > 0 {
				out[idx].EventID = r.EventID
			}
			if out[idx].TrustSource == "" && tsrc != "" {
				out[idx].TrustSource = tsrc
			}
			continue
		}
		seen[key] = len(out)
		out = append(out, UntrustedEventRef{
			EventID:     r.EventID,
			Source:      src,
			Type:        typ,
			Actor:       act,
			TrustSource: tsrc,
		})
		if len(out) >= maxUntrustedEventRefs {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeTrustEventScope validates and canonicalizes a trust-event scope ("actor" or "category").
func NormalizeTrustEventScope(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "actor", "exact":
		return "actor", nil
	case "category", "type":
		return "category", nil
	default:
		return "", newErr(fmt.Sprintf("invalid trust_event_scope %q (expected actor or category)", raw), 400)
	}
}

// BuildTrustRulesFromUntrustedRefs converts recorded untrusted event refs into trusted EventTrustRule entries.
func BuildTrustRulesFromUntrustedRefs(refs []UntrustedEventRef, scope, note string) ([]EventTrustRule, error) {
	normScope, err := NormalizeTrustEventScope(scope)
	if err != nil {
		return nil, err
	}
	normRefs := NormalizeUntrustedEventRefs(refs)
	if len(normRefs) == 0 {
		return nil, nil
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	cleanNote := strings.TrimSpace(note)
	rawRules := make([]EventTrustRule, 0, len(normRefs))
	for _, ref := range normRefs {
		actor := ref.Actor
		if normScope == "category" {
			actor = ""
		}
		rawRules = append(rawRules, EventTrustRule{
			Source:    ref.Source,
			Type:      ref.Type,
			Actor:     actor,
			Trust:     "trusted",
			Note:      cleanNote,
			UpdatedAt: nowStr,
		})
	}
	return normalizeEventTrustRules(rawRules), nil
}

// FormatUntrustedEventRefs renders untrusted event refs for human-facing summaries.
func FormatUntrustedEventRefs(refs []UntrustedEventRef) string {
	norm := NormalizeUntrustedEventRefs(refs)
	if len(norm) == 0 {
		return ""
	}
	parts := make([]string, 0, len(norm))
	for _, ref := range norm {
		label := ref.Source + " · " + ref.Type
		if ref.Actor != "" {
			label += " (actor: " + ref.Actor + ")"
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func marshalUntrustedEventsJSON(refs []UntrustedEventRef) string {
	norm := NormalizeUntrustedEventRefs(refs)
	if len(norm) == 0 {
		return "[]"
	}
	raw, err := json.Marshal(norm)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func unmarshalUntrustedEventsJSON(raw string) []UntrustedEventRef {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var refs []UntrustedEventRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil
	}
	return NormalizeUntrustedEventRefs(refs)
}

// OwnerPolicy stores owner-controlled security policy in `~/.fleet/assistant-policy.json`.
type OwnerPolicy struct {
	Capabilities          OwnerCapabilities `json:"capabilities"`
	PathGrants            []POSIXPathGrant  `json:"path_grants,omitempty"`
	EventTrust            []EventTrustRule  `json:"event_trust,omitempty"`
	UntrustedAllowNetwork bool              `json:"untrusted_allow_network,omitempty"`
}

// DefaultOwnerPolicy returns the baseline owner policy.
func DefaultOwnerPolicy() OwnerPolicy {
	return OwnerPolicy{
		Capabilities: DefaultOwnerCapabilities(),
	}
}

// LoadOwnerPolicy reads assistant-policy.json from stateDir (returning DefaultOwnerPolicy if missing).
func LoadOwnerPolicy(stateDir string) (OwnerPolicy, error) {
	if strings.TrimSpace(stateDir) == "" {
		return DefaultOwnerPolicy(), nil
	}
	p := paths.AssistantPolicyPath(stateDir)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultOwnerPolicy(), nil
		}
		return OwnerPolicy{}, err
	}
	pol := DefaultOwnerPolicy()
	if err := json.Unmarshal(raw, &pol); err != nil {
		return OwnerPolicy{}, fmt.Errorf("parse %s: %w", p, err)
	}
	pol.EventTrust = normalizeEventTrustRules(pol.EventTrust)
	return pol, nil
}

// SaveOwnerPolicy writes assistant-policy.json atomically to stateDir.
func SaveOwnerPolicy(stateDir string, pol OwnerPolicy) error {
	pol.EventTrust = normalizeEventTrustRules(pol.EventTrust)
	raw, err := json.MarshalIndent(pol, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = paths.WriteFileAtomic(paths.AssistantPolicyPath(stateDir), raw, 0o640, nil, nil)
	return err
}

func normalizeEventTrustRules(in []EventTrustRule) []EventTrustRule {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]int, len(in))
	out := make([]EventTrustRule, 0, len(in))
	for _, r := range in {
		src := strings.ToLower(strings.TrimSpace(r.Source))
		typ := strings.ToLower(strings.TrimSpace(r.Type))
		act := strings.TrimSpace(r.Actor)
		trust := strings.ToLower(strings.TrimSpace(r.Trust))
		if src == "" || typ == "" || (trust != "trusted" && trust != "untrusted") {
			continue
		}
		norm := EventTrustRule{
			Source:    src,
			Type:      typ,
			Actor:     act,
			Trust:     trust,
			Note:      strings.TrimSpace(r.Note),
			UpdatedAt: strings.TrimSpace(r.UpdatedAt),
		}
		key := src + "\x00" + typ + "\x00" + strings.ToLower(act)
		if idx, ok := seen[key]; ok {
			out[idx] = norm
			continue
		}
		seen[key] = len(out)
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// UpsertEventTrustRule inserts, updates, or removes an EventTrustRule in rules.
func UpsertEventTrustRule(rules []EventTrustRule, rule EventTrustRule, remove bool) []EventTrustRule {
	src := strings.ToLower(strings.TrimSpace(rule.Source))
	typ := strings.ToLower(strings.TrimSpace(rule.Type))
	act := strings.TrimSpace(rule.Actor)
	if src == "" || typ == "" {
		return normalizeEventTrustRules(rules)
	}
	key := src + "\x00" + typ + "\x00" + strings.ToLower(act)
	out := make([]EventTrustRule, 0, len(rules)+1)
	replaced := false
	for _, cur := range normalizeEventTrustRules(rules) {
		curKey := cur.Source + "\x00" + cur.Type + "\x00" + strings.ToLower(cur.Actor)
		if curKey == key {
			if remove {
				continue
			}
			rule.UpdatedAt = cmp.Or(strings.TrimSpace(rule.UpdatedAt), time.Now().UTC().Format(time.RFC3339))
			out = append(out, rule)
			replaced = true
			continue
		}
		out = append(out, cur)
	}
	if !remove && !replaced {
		rule.UpdatedAt = cmp.Or(strings.TrimSpace(rule.UpdatedAt), time.Now().UTC().Format(time.RFC3339))
		out = append(out, rule)
	}
	return normalizeEventTrustRules(out)
}

func matchEventSource(ruleSrc, evSrc string) bool {
	if ruleSrc == evSrc {
		return true
	}
	if prefix, ok := strings.CutSuffix(ruleSrc, ":*"); ok {
		return evSrc == prefix || strings.HasPrefix(evSrc, prefix+":")
	}
	return false
}

// EvaluateEventTrust deterministically classifies ev as trusted or untrusted.
// Precedence: (source, type, actor) -> (source, type) -> (source, *, actor) -> (source, *) -> built-in defaults.
func EvaluateEventTrust(rules []EventTrustRule, ev events.Event, trustedDeviceFn func(string) bool) (trusted bool, ruleSource string) {
	evSrc := strings.ToLower(strings.TrimSpace(ev.Source))
	evType := strings.ToLower(strings.TrimSpace(ev.Type))
	evActor := strings.ToLower(strings.TrimSpace(ev.Actor))

	normRules := normalizeEventTrustRules(rules)
	matchPass := func(wantType, wantActor string) (bool, string, bool) {
		for _, r := range normRules {
			if !matchEventSource(r.Source, evSrc) {
				continue
			}
			if r.Type != wantType {
				continue
			}
			if strings.ToLower(r.Actor) != wantActor {
				continue
			}
			label := fmt.Sprintf("rule:%s/%s", r.Source, r.Type)
			if r.Actor != "" {
				label += "/" + r.Actor
			}
			return r.Trust == "trusted", label, true
		}
		return false, "", false
	}

	if evActor != "" {
		if tr, lbl, ok := matchPass(evType, evActor); ok {
			return tr, lbl
		}
	}
	if tr, lbl, ok := matchPass(evType, ""); ok {
		return tr, lbl
	}
	if evActor != "" {
		if tr, lbl, ok := matchPass("*", evActor); ok {
			return tr, lbl
		}
	}
	if tr, lbl, ok := matchPass("*", ""); ok {
		return tr, lbl
	}

	return defaultEventTrust(ev, evType, trustedDeviceFn)
}

func defaultEventTrust(ev events.Event, evType string, trustedDeviceFn func(string) bool) (bool, string) {
	switch {
	case strings.HasPrefix(evType, "infra."),
		strings.HasPrefix(evType, "usage."),
		strings.HasPrefix(evType, "memory."):
		return true, "default:internal"
	case evType == "mcp.oauth":
		src := strings.ToLower(strings.TrimSpace(ev.Source))
		if src == "assistant" || src == "fleet" {
			return true, "default:internal"
		}
		return false, "default:untrusted_internal_spoof"
	case evType == "agent.watch", evType == "agent.handoff", evType == "agent.transition":
		if v, ok := ev.Payload["origin_trusted"].(bool); ok {
			if v {
				return true, "default:trusted_device"
			}
			return false, "default:untrusted_device"
		}
		if trustedDeviceFn != nil && ev.Payload != nil {
			if dev, _ := ev.Payload["device"].(string); strings.TrimSpace(dev) != "" && trustedDeviceFn(dev) {
				return true, "default:trusted_device"
			}
		}
		return false, "default:untrusted_device"
	default:
		if conv, ok := extractConversationPayload(ev); ok && conv.IsDelegation && conv.AuthorizedDelegation {
			if strings.TrimSpace(strVal(ev.Payload["origin_plugin"])) != "" {
				return true, "default:authorized_conversation_delegation"
			}
		}
		return false, "default:external"
	}
}

// EvaluateBatchTrust returns true only when batch is non-empty and every event in batch is trusted.
func EvaluateBatchTrust(rules []EventTrustRule, batch []events.Event, trustedDeviceFn func(string) bool) bool {
	if len(batch) == 0 {
		return false
	}
	for _, ev := range batch {
		trusted, _ := EvaluateEventTrust(rules, ev, trustedDeviceFn)
		if !trusted {
			return false
		}
	}
	return true
}

// ApprovalTicketSigner mints and verifies single-use, short-lived HMAC approval tickets on `fleet serve`.
type ApprovalTicketSigner struct {
	secret []byte
	nowFn  func() time.Time

	mu       sync.Mutex
	consumed map[string]int64
}

// NewApprovalTicketSigner creates a ticket signer using secret (or a random ephemeral key if empty).
func NewApprovalTicketSigner(secret []byte) *ApprovalTicketSigner {
	key := append([]byte(nil), secret...)
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	return &ApprovalTicketSigner{
		secret:   key,
		nowFn:    time.Now,
		consumed: make(map[string]int64),
	}
}

func ticketArgsHash(argsJSON string) string {
	sum := sha256.Sum256([]byte(cmp.Or(strings.TrimSpace(argsJSON), "{}")))
	return hex.EncodeToString(sum[:])
}

func (s *ApprovalTicketSigner) computeMAC(approvalID, action, argsHash, nonce string, exp int64) []byte {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = fmt.Fprintf(mac, "%s\n%s\n%s\n%s\n%d", approvalID, action, argsHash, nonce, exp)
	return mac.Sum(nil)
}

// Sign creates a single-use HMAC ticket bound to (approvalID, action, sha256(argsJSON), exp).
func (s *ApprovalTicketSigner) Sign(approvalID, action, argsJSON string, ttl time.Duration) string {
	if s == nil {
		return ""
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	var nb [12]byte
	_, _ = rand.Read(nb[:])
	nonce := hex.EncodeToString(nb[:])
	exp := s.nowFn().UTC().Add(ttl).Unix()
	argsHash := ticketArgsHash(argsJSON)
	sig := hex.EncodeToString(s.computeMAC(strings.TrimSpace(approvalID), strings.TrimSpace(action), argsHash, nonce, exp))
	return fmt.Sprintf("v1.%d.%s.%s", exp, nonce, sig)
}

// VerifyAndConsume validates a ticket against (approvalID, action, argsJSON) and prevents replay.
func (s *ApprovalTicketSigner) VerifyAndConsume(ticket, approvalID, action, argsJSON string) error {
	if s == nil {
		return newErr("approval ticket signer unavailable", 503)
	}
	parts := strings.Split(strings.TrimSpace(ticket), ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return newErr("invalid approval ticket format", 403)
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return newErr("invalid approval ticket expiry", 403)
	}
	nowUnix := s.nowFn().UTC().Unix()
	if nowUnix > exp {
		return newErr("approval ticket expired", 403)
	}
	nonce := parts[2]
	if nonce == "" {
		return newErr("missing approval ticket nonce", 403)
	}
	gotSig, err := hex.DecodeString(parts[3])
	if err != nil {
		return newErr("invalid approval ticket signature", 403)
	}
	wantSig := s.computeMAC(strings.TrimSpace(approvalID), strings.TrimSpace(action), ticketArgsHash(argsJSON), nonce, exp)
	if !hmac.Equal(gotSig, wantSig) {
		return newErr("approval ticket signature mismatch", 403)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.consumed {
		if e < nowUnix {
			delete(s.consumed, k)
		}
	}
	if _, used := s.consumed[nonce]; used {
		return newErr("approval ticket already used", 403)
	}
	s.consumed[nonce] = exp
	return nil
}

// EnsureSecretFile loads a hex secret from path or creates a fresh 32-byte secret atomically.
func EnsureSecretFile(path string, mode os.FileMode, uid, gid *int) (string, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(raw)); len(tok) >= 32 {
			return tok, nil
		}
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := paths.EnsureDir(dir, 0o700, uid, gid); err != nil {
			return "", err
		}
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf[:])
	if _, err := paths.WriteFileAtomic(path, []byte(tok+"\n"), mode, uid, gid); err != nil {
		return "", err
	}
	return tok, nil
}
