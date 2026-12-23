package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestEvaluateEventTrustPrecedenceAndBatch(t *testing.T) {
	t.Parallel()
	rules := []EventTrustRule{
		{Source: "slack", Type: "*", Trust: "untrusted"},
		{Source: "slack:socket:*", Type: "slack.dm", Trust: "untrusted"},
		{Source: "slack:socket:*", Type: "slack.dm", Actor: "U12345", Trust: "trusted"},
		{Source: "github:webhook", Type: "github.push", Trust: "trusted"},
	}

	dmOwner := events.Event{Source: "slack:socket:personal", Type: "slack.dm", Actor: "U12345"}
	if tr, _ := EvaluateEventTrust(rules, dmOwner, nil); !tr {
		t.Fatalf("expected actor-specific rule to trust owner Slack DM")
	}

	dmOther := events.Event{Source: "slack:socket:personal", Type: "slack.dm", Actor: "U99999"}
	if tr, _ := EvaluateEventTrust(rules, dmOther, nil); tr {
		t.Fatalf("expected non-matching actor Slack DM to remain untrusted")
	}

	ghPush := events.Event{Source: "github:webhook", Type: "github.push"}
	if tr, _ := EvaluateEventTrust(rules, ghPush, nil); !tr {
		t.Fatalf("expected explicit github.push rule to be trusted")
	}

	internalEv := events.Event{Source: "infra", Type: "infra.tls_renewed"}
	if tr, _ := EvaluateEventTrust(rules, internalEv, nil); !tr {
		t.Fatalf("expected built-in internal infra.* event to be trusted")
	}

	trustedAgent := events.Event{
		Source:  "agents",
		Type:    "agent.watch",
		Payload: map[string]any{"origin_trusted": true},
	}
	if tr, _ := EvaluateEventTrust(rules, trustedAgent, nil); !tr {
		t.Fatalf("expected origin_trusted=true agent.watch to be trusted")
	}
	untrustedAgent := events.Event{
		Source:  "agents",
		Type:    "agent.watch",
		Payload: map[string]any{"origin_trusted": false},
	}
	if tr, _ := EvaluateEventTrust(rules, untrustedAgent, nil); tr {
		t.Fatalf("expected origin_trusted=false agent.watch to be untrusted")
	}

	trDM, _ := EvaluateEventTrust(rules, dmOwner, nil)
	trGH, _ := EvaluateEventTrust(rules, ghPush, nil)
	trOther, _ := EvaluateEventTrust(rules, dmOther, nil)
	if !trDM || !trGH || trOther {
		t.Fatalf("expected monotonic trust propagation to pass only when all events are trusted (dm=%v gh=%v other=%v)", trDM, trGH, trOther)
	}

	// Owner delegation from a conversation-capable plugin is trusted by default; missing origin_plugin, self, or authorization stays untrusted.
	delegOK := events.Event{
		Source: "plugin:slacker",
		Type:   "slack.delegation",
		Actor:  "UADMIN",
		Payload: map[string]any{
			"origin_plugin": "slacker",
			"stream_source": "events",
			"conversation": map[string]any{
				"provider":              "slack",
				"signal":                "delegation",
				"is_self":               true,
				"is_delegation":         true,
				"authorized_delegation": true,
			},
		},
	}
	if tr, src := EvaluateEventTrust(nil, delegOK, nil); !tr || src != "default:authorized_conversation_delegation" {
		t.Fatalf("expected authorized plugin delegation trusted, got tr=%v src=%q", tr, src)
	}
	for _, bad := range []events.Event{
		{
			Source: "slack:webhook", Type: "slack.delegation", Actor: "UADMIN",
			Payload: map[string]any{"conversation": map[string]any{"provider": "slack", "signal": "delegation", "is_delegation": true, "authorized_delegation": true}},
		},
		{
			Source: "plugin:slacker", Type: "slack.delegation", Actor: "UOTHER",
			Payload: map[string]any{"origin_plugin": "slacker", "conversation": map[string]any{"provider": "slack", "signal": "delegation", "is_delegation": true, "authorized_delegation": false}},
		},
	} {
		if tr, _ := EvaluateEventTrust(nil, bad, nil); tr {
			t.Fatalf("expected non-matching delegation untrusted: %+v", bad)
		}
	}
	overrideRules := []EventTrustRule{{Source: "plugin:slacker", Type: "slack.delegation", Trust: "untrusted"}}
	if tr, _ := EvaluateEventTrust(overrideRules, delegOK, nil); tr {
		t.Fatalf("expected explicit untrusted rule to override default conversation delegation trust")
	}
}

func TestApprovalTicketSignerVerifyConsumeTamperExpiry(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()
	signer := NewApprovalTicketSigner([]byte("0123456789abcdef0123456789abcdef"))
	signer.nowFn = func() time.Time { return now }

	args := `{"path":"/tmp/vault","mode":"read_only"}`
	ticket := signer.Sign("apr-1", "host_acl_grant", args, 60*time.Second)
	if ticket == "" {
		t.Fatalf("expected non-empty ticket")
	}

	if err := signer.VerifyAndConsume(ticket, "apr-1", "host_acl_grant", `{"path":"/etc","mode":"read_write"}`); err == nil {
		t.Fatalf("expected tampered args to fail verification")
	}
	if err := signer.VerifyAndConsume(ticket, "apr-1", "other_action", args); err == nil {
		t.Fatalf("expected wrong action to fail verification")
	}
	if err := signer.VerifyAndConsume(ticket, "apr-1", "host_acl_grant", args); err != nil {
		t.Fatalf("expected valid ticket verification to pass: %v", err)
	}
	if err := signer.VerifyAndConsume(ticket, "apr-1", "host_acl_grant", args); err == nil {
		t.Fatalf("expected replay of consumed ticket to fail")
	}

	expiredTicket := signer.Sign("apr-2", "host_acl_grant", args, 5*time.Second)
	now = now.Add(10 * time.Second)
	if err := signer.VerifyAndConsume(expiredTicket, "apr-2", "host_acl_grant", args); err == nil {
		t.Fatalf("expected expired ticket to fail")
	}
}

func TestOwnerPolicyRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pol := DefaultOwnerPolicy()
	pol.UntrustedAllowNetwork = true
	pol.EventTrust = UpsertEventTrustRule(pol.EventTrust, EventTrustRule{
		Source: "github:webhook",
		Type:   "github.pr.review_requested",
		Trust:  "trusted",
		Note:   "approved",
	}, false)
	if err := SaveOwnerPolicy(dir, pol); err != nil {
		t.Fatalf("SaveOwnerPolicy: %v", err)
	}
	loadedPol, err := LoadOwnerPolicy(dir)
	if err != nil {
		t.Fatalf("LoadOwnerPolicy: %v", err)
	}
	if !loadedPol.UntrustedAllowNetwork || len(loadedPol.EventTrust) != 1 || !loadedPol.Capabilities.OwnerHostACL {
		t.Fatalf("unexpected loaded policy: %+v", loadedPol)
	}

	secPath := filepath.Join(dir, "admin.token")
	tok1, err := EnsureSecretFile(secPath, 0o600, nil, nil)
	if err != nil || len(tok1) != 64 {
		t.Fatalf("EnsureSecretFile: tok=%q err=%v", tok1, err)
	}
	tok2, err := EnsureSecretFile(secPath, 0o600, nil, nil)
	if err != nil || tok1 != tok2 {
		t.Fatalf("EnsureSecretFile idempotency failed: %q != %q (%v)", tok1, tok2, err)
	}
	if info, statErr := os.Stat(secPath); statErr != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected secret file mode: %v %v", info.Mode(), statErr)
	}
}

func TestObsidianSyncDoctorRunningWithoutLocalBin(t *testing.T) {
	t.Parallel()
	eng := &Engine{
		Probes: DoctorProbes{
			FindOB:       func() string { return "" },
			OBRunningFor: func(name, _ string) bool { return name == "" },
		},
	}
	chk := eng.checkObsidianSyncForDoctor("", "/Users/owner/Notes")
	if chk.Status != "ok" || !strings.Contains(chk.Detail, "external -> /Users/owner/Notes") {
		t.Fatalf("expected ok external running check, got %+v", chk)
	}
}

func TestObsidianSyncDoctorOptionalStatuses(t *testing.T) {
	t.Parallel()
	plainVault := t.TempDir()
	linkedVault := t.TempDir()
	if err := os.MkdirAll(filepath.Join(linkedVault, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		vaultPath string
		obBin     string
		want      string
	}{
		{name: "plain_no_ob", vaultPath: plainVault, obBin: "", want: "skip"},
		{name: "plain_with_ob", vaultPath: plainVault, obBin: "/opt/homebrew/bin/ob", want: "skip"},
		{name: "linked_no_ob", vaultPath: linkedVault, obBin: "", want: "skip"},
		{name: "linked_with_ob_stopped", vaultPath: linkedVault, obBin: "/opt/homebrew/bin/ob", want: "warn"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eng := &Engine{
				Probes: DoctorProbes{
					FindOB:       func() string { return tc.obBin },
					OBRunningFor: func(string, string) bool { return false },
				},
			}
			chk := eng.checkObsidianSyncForDoctor("", tc.vaultPath)
			if chk.Status != tc.want {
				t.Fatalf("checkObsidianSyncForDoctor(%s) status=%q, want %q (%+v)", tc.name, chk.Status, tc.want, chk)
			}
		})
	}
}

func TestMCPOAuthEventTrustRequiresInternalSource(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"webhook", "external:hook", "github:webhook", "slack:socket:personal", ""} {
		if trusted, reason := EvaluateEventTrust(nil, events.Event{Type: "mcp.oauth", Source: src}, nil); trusted {
			t.Fatalf("expected spoofed mcp.oauth from source %q to be untrusted, got trusted (%s)", src, reason)
		}
	}
	for _, src := range []string{"assistant", "fleet"} {
		if trusted, reason := EvaluateEventTrust(nil, events.Event{Type: "mcp.oauth", Source: src}, nil); !trusted {
			t.Fatalf("expected internal mcp.oauth from source %q to be trusted, got untrusted (%s)", src, reason)
		}
	}
}

func TestUntrustedEventRefNormalizationAndTrustRuleBuilder(t *testing.T) {
	t.Parallel()
	in := []UntrustedEventRef{
		{Source: " Plugin:Slacker ", Type: " Slack.Message ", Actor: " U123 "},
		{Source: "plugin:slacker", Type: "slack.message", Actor: "u123"}, // case-insensitive dup
		{Source: "", Type: "slack.message", Actor: "U999"},               // missing source dropped
		{Source: "github:webhook", Type: "", Actor: "octocat"},           // missing type dropped
		{Source: "github:webhook", Type: "github.pr_comment", Actor: ""},
	}
	norm := NormalizeUntrustedEventRefs(in)
	if len(norm) != 2 {
		t.Fatalf("expected 2 normalized refs, got %+v", norm)
	}
	if norm[0].Source != "plugin:slacker" || norm[0].Type != "slack.message" || norm[0].Actor != "U123" {
		t.Fatalf("unexpected first normalized ref: %+v", norm[0])
	}
	if got := FormatUntrustedEventRefs(norm); got != "plugin:slacker · slack.message (actor: U123), github:webhook · github.pr_comment" {
		t.Fatalf("unexpected formatted refs: %q", got)
	}

	// Cap at maxUntrustedEventRefs.
	var many []UntrustedEventRef
	for i := range 15 {
		many = append(many, UntrustedEventRef{Source: "webhook", Type: "evt." + string(rune('a'+i))})
	}
	if capped := NormalizeUntrustedEventRefs(many); len(capped) != maxUntrustedEventRefs {
		t.Fatalf("expected %d capped refs, got %d", maxUntrustedEventRefs, len(capped))
	}

	if _, err := NormalizeTrustEventScope("global"); err == nil {
		t.Fatal("expected invalid trust_event_scope error")
	}

	actorRules, err := BuildTrustRulesFromUntrustedRefs(norm, "actor", "approved in UI")
	if err != nil {
		t.Fatalf("BuildTrustRulesFromUntrustedRefs(actor) failed: %v", err)
	}
	if len(actorRules) != 2 || actorRules[0].Actor != "U123" || actorRules[0].Trust != "trusted" || actorRules[0].Note != "approved in UI" {
		t.Fatalf("unexpected actor rules: %+v", actorRules)
	}

	catRules, err := BuildTrustRulesFromUntrustedRefs(norm, "category", "approved category")
	if err != nil {
		t.Fatalf("BuildTrustRulesFromUntrustedRefs(category) failed: %v", err)
	}
	if len(catRules) != 2 || catRules[0].Actor != "" || catRules[1].Actor != "" || catRules[0].Trust != "trusted" {
		t.Fatalf("unexpected category rules: %+v", catRules)
	}
}
