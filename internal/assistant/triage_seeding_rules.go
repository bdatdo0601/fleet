package assistant

import (
	"cmp"
	"database/sql"
	"encoding/json"

	"github.com/bdatdo0601/fleet/internal/registry"
)

type builtinTriageRuleSeed struct {
	ID           string
	Position     int
	Name         string
	MatchExpr    string
	Action       string
	ActionParams TriageRuleActionParams
	Reason       string
}

var builtinTriageRuleSeeds = []builtinTriageRuleSeed{
	{
		ID:        "builtin-critical-system",
		Position:  10,
		Name:      "Critical System Escalation",
		MatchExpr: `severity == "critical" && (type startsWith "agent." || type startsWith "infra." || type startsWith "gateway." || type startsWith "scheduler." || type startsWith "host." || type startsWith "fleet.")`,
		Action:    TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{
			Channel:    "general",
			Priority:   95,
			NotifyMode: "urgent",
		},
		Reason: "Critical Fleet infrastructure or agent errors escalate immediately to general.",
	},
	{
		ID:        "builtin-agent-handoff-watch",
		Position:  20,
		Name:      "Agent Handoff & Watch (Active Topic)",
		MatchExpr: `type in ["agent.handoff", "agent.watch", "agent.waiting_dwell"] && has_active_topic`,
		Action:    TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{
			Priority:   90,
			NotifyMode: "urgent",
		},
		Reason: "Route agent handoff, watch, or waiting dwell directly into its active owning topic.",
	},
	{
		ID:        "builtin-agent-unowned-briefing",
		Position:  25,
		Name:      "Agent Alert -> Briefing",
		MatchExpr: `type in ["agent.handoff", "agent.watch", "agent.waiting_dwell"] && !has_active_topic`,
		Action:    TriageRuleActionSurfaceBriefing,
		ActionParams: TriageRuleActionParams{
			Urgency:    "action",
			Priority:   85,
			NotifyMode: "notify",
		},
		Reason: "Surface unowned or briefing-owned agent handoff, watch, or dwell alert on Briefing without opening or reviving a topic.",
	},
	{
		ID:        "builtin-recovery-resolves-briefing",
		Position:  30,
		Name:      "Recovery Auto-Resolves Active Briefing",
		MatchExpr: `has_active_briefing && (type in ["github.ci.succeeded", "github.pr.merged", "github.pr.closed", "github.issue.closed", "infra.device_recovered"] || conv_signal in ["resolved", "completed"])`,
		Action:    TriageRuleActionResolveBriefing,
		ActionParams: TriageRuleActionParams{
			ResolutionReason: "Recovered or completed upstream.",
		},
		Reason: "Resolve an active Briefing item when matching CI, PR, issue, device, or thread completes.",
	},
	{
		ID:        "builtin-github-routine-noise",
		Position:  40,
		Name:      "GitHub Routine Chatter",
		MatchExpr: `source == "github" && (type in ["github.push", "github.ping", "github.create", "github.delete", "github.fork", "github.watch", "github.star", "github.ci.succeeded", "github.workflow_job.queued", "github.workflow_job.in_progress", "github.workflow_job.completed", "github.check_run.created", "github.check_run.in_progress", "github.check_suite.requested"] || ((type == "github.workflow_run.completed" || type == "github.check_run.completed") && (payload.conclusion in ["success", "neutral", "skipped"] || state in ["success", "completed"])))`,
		Action:    TriageRuleActionNoise,
		Reason:    "Drop routine GitHub push, star, watch, and passing CI/workflow job noise.",
	},
	{
		ID:        "builtin-agent-routine-chatter",
		Position:  50,
		Name:      "Agent Lifecycle Chatter",
		MatchExpr: `type in ["agent.started", "agent.tool_call", "agent.tool_result", "agent.heartbeat", "agent.typing", "agent.idle", "agent.ping", "agent.context_compacted", "agent.session_closed"] || (type == "agent.transition" && !(severity in ["error", "critical"]))`,
		Action:    TriageRuleActionNoise,
		Reason:    "Keep live session UI updates outside Briefing while filtering noisy lifecycle chatter.",
	},
	{
		ID:        "builtin-conv-self-with-briefing",
		Position:  60,
		Name:      "Conversation Self-Reply on Active Briefing",
		MatchExpr: `conv_is_self && has_active_briefing`,
		Action:    TriageRuleActionPassToLLM,
		ActionParams: TriageRuleActionParams{
			Note: "User replied on an active Briefing thread; check whether the open loop is resolved.",
		},
		Reason: "Evaluate user self-replies when an active Briefing exists for the same thread.",
	},
	{
		ID:        "builtin-conv-self-echo",
		Position:  70,
		Name:      "Conversation Self Echo",
		MatchExpr: `conv_is_self || type matches "\\.self$"`,
		Action:    TriageRuleActionNoise,
		Reason:    "Ignore user self-echoes when no active Briefing is tracking the thread.",
	},
	{
		ID:        "builtin-protected-security-mail",
		Position:  80,
		Name:      "Protected Account Security & Invites",
		MatchExpr: `(category == "mail" && (title_lower contains "security alert" || title_lower contains "sign-in" || title_lower contains "verification code" || title_lower contains "two-factor" || title_lower contains "password" || title_lower contains "account" || title_lower contains "unauthorized" || title_lower contains "suspicious")) || (category == "calendar" && (type contains "invite" || title_lower contains "invitation"))`,
		Action:    TriageRuleActionPassToLLM,
		ActionParams: TriageRuleActionParams{
			CannotMarkNoise: true,
			MinUrgency:      "action",
			Note:            "Protected account security, verification, or calendar invitation notice.",
		},
		Reason: "Guarantee security alerts, account notices, and calendar invitations always reach Triage LLM with action urgency.",
	},
}

const insertIgnoreBuiltinRuleSQL = `INSERT OR IGNORE INTO assistant_triage_rules(
	id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at
) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, '', 0, '', ?, ?)`

const upsertBuiltinRuleSQL = `INSERT INTO assistant_triage_rules(
	id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at
) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, '', 0, '', ?, ?)
ON CONFLICT(id) DO UPDATE SET
	position = excluded.position,
	name = excluded.name,
	origin = excluded.origin,
	match_expr = excluded.match_expr,
	action = excluded.action,
	action_params_json = excluded.action_params_json,
	reason = excluded.reason,
	updated_at = excluded.updated_at`

func execBuiltinTriageRuleSeeds(execer interface {
	Exec(string, ...any) (sql.Result, error)
}, stmt, now string,
) error {
	ts := cmp.Or(now, registry.NowISO())
	for _, seed := range builtinTriageRuleSeeds {
		paramsRaw, err := json.Marshal(seed.ActionParams)
		if err != nil {
			return err
		}
		if _, err := execer.Exec(
			stmt,
			seed.ID, seed.Position, seed.Name, TriageRuleOriginBuiltin, seed.MatchExpr, seed.Action, string(paramsRaw), seed.Reason, ts, ts,
		); err != nil {
			return err
		}
	}
	return nil
}

func seedBuiltinTriageRulesDB(db *sql.DB, now string) error {
	if db == nil {
		return nil
	}
	return execBuiltinTriageRuleSeeds(db, insertIgnoreBuiltinRuleSQL, now)
}

func ensureBuiltinTriageRulesSeededDB(db *sql.DB) error {
	if db == nil {
		return nil
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM assistant_triage_rules`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	return seedBuiltinTriageRulesDB(db, registry.NowISO())
}

// syncBuiltinTriageRulesTx upserts builtin triage rules by ID inside an active transaction,
// leaving user-created rules intact.
func syncBuiltinTriageRulesTx(tx *sql.Tx, now string) error {
	if tx == nil {
		return nil
	}
	return execBuiltinTriageRuleSeeds(tx, upsertBuiltinRuleSQL, now)
}
