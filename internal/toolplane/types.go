// Package toolplane implements Fleet's unified Skill Pack catalog, Cedar policy engine,
// optional Jev risk guard, 1Password-backed Accounts & fltsec_ Fetch Proxy, unified HITL
// approvals & Session Grants, and shared Seatbelt Code Mode runtime.
package toolplane

import (
	"net/http"
	"strings"
)

// Error represents a Tool Plane error carrying an HTTP status code.
type Error struct {
	Msg    string
	Status int
	Code   string
}

func (e *Error) Error() string { return e.Msg }

// HTTPStatus returns the associated HTTP status code.
func (e *Error) HTTPStatus() int {
	if e.Status == 0 {
		return http.StatusBadRequest
	}
	return e.Status
}

func newErr(status int, code, msg string) *Error {
	return &Error{Msg: msg, Status: status, Code: code}
}

// PrincipalKind identifies the caller class.
type PrincipalKind string

const (
	PrincipalAssistant PrincipalKind = "assistant"
	PrincipalSession   PrincipalKind = "session"
	PrincipalAdmin     PrincipalKind = "admin"
)

// Principal describes the authenticated caller invoking Tool Plane operations.
type Principal struct {
	Kind      PrincipalKind `json:"kind"`
	ID        string        `json:"id"`
	Device    string        `json:"device,omitempty"`
	Group     string        `json:"group,omitempty"`   // admin | managed
	Profile   string        `json:"profile,omitempty"` // personal | work
	Tags      []string      `json:"tags,omitempty"`
	Repo      string        `json:"repo,omitempty"`
	Harness   string        `json:"harness,omitempty"`
	SessionID string        `json:"session_id,omitempty"`
	Grant     string        `json:"grant,omitempty"`
	Channel   string        `json:"channel,omitempty"`
	TopicID   string        `json:"topic_id,omitempty"`
	RunID     string        `json:"run_id,omitempty"`
	TrustTier string        `json:"trust_tier,omitempty"` // trusted | untrusted
	Source    string        `json:"source,omitempty"`     // chat | event | schedule | session | ui
}

// EntityUID returns the Cedar EntityUID string for this principal.
func (p Principal) EntityUID() (typ, id string) {
	id = p.ID
	if id == "" {
		id = p.Device
	}
	if id == "" {
		id = "anonymous"
	}
	switch p.Kind {
	case PrincipalAssistant:
		return "Fleet::Assistant", id
	case PrincipalAdmin:
		return "Fleet::Admin", id
	default:
		return "Fleet::Session", id
	}
}

// PackRuntime identifies how a Skill Pack executes tools.
type PackRuntime string

const (
	RuntimeBuiltin PackRuntime = "builtin"
	RuntimeDaemon  PackRuntime = "daemon"
	RuntimeBundle  PackRuntime = "bundle"
	RuntimeOpenAPI PackRuntime = "openapi"
	RuntimeGraphQL PackRuntime = "graphql"
	RuntimeMCP     PackRuntime = "mcp"
)

// ToolEffect classifies a tool as read-only query or state-changing mutation.
type ToolEffect string

const (
	EffectQuery    ToolEffect = "query"
	EffectMutation ToolEffect = "mutation"
)

// TagSelector defines boolean tag filters for pack visibility.
type TagSelector struct {
	Any []string `json:"any,omitempty"`
	All []string `json:"all,omitempty"`
	Not []string `json:"not,omitempty"`
}

// ExposureSpec defines default visibility constraints for a pack.
type ExposureSpec struct {
	Profile string      `json:"profile,omitempty"` // personal | work | any
	Tags    TagSelector `json:"tags"`
	Repos   []string    `json:"repos,omitempty"`
}

// ApprovalDefaultSpec declares default approval behavior for tools in a pack.
type ApprovalDefaultSpec struct {
	Default              string   `json:"default,omitempty"` // never | writes_only | always
	RequireApprovalTools []string `json:"require_approval_tools,omitempty"`
}

// Pack describes one Skill Pack registered in the unified catalog.
type Pack struct {
	Slug          string              `json:"slug"`
	Title         string              `json:"title,omitempty"`
	Description   string              `json:"description,omitempty"`
	Runtime       PackRuntime         `json:"runtime"`
	PluginName    string              `json:"plugin_name,omitempty"`
	SkillName     string              `json:"skill_name,omitempty"`
	ActiveVersion string              `json:"active_version,omitempty"`
	SHA256        string              `json:"sha256,omitempty"`
	TrustStatus   string              `json:"trust_status,omitempty"` // trusted | unapproved | modified
	Enabled       bool                `json:"enabled"`
	Endpoint      string              `json:"endpoint,omitempty"`
	AccountRef    string              `json:"account_ref,omitempty"`
	Exposure      ExposureSpec        `json:"exposure"`
	Approval      ApprovalDefaultSpec `json:"approval"`
	HasUI         bool                `json:"has_ui,omitempty"`
	HasSQLite     bool                `json:"has_sqlite,omitempty"`
	ToolCount     int                 `json:"tool_count"`
	ReadOnly      bool                `json:"read_only,omitempty"`
	SkillContent  string              `json:"-"`
	Files         map[string]string   `json:"-"`
	Tools         []ToolDef           `json:"tools,omitempty"`
	UpdatedAt     string              `json:"updated_at,omitempty"`
}

// PackSummary is a compact index item sent to agents and WS deltas (zero schema bloat).
type PackSummary struct {
	Slug        string   `json:"slug"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Runtime     string   `json:"runtime"`
	PluginName  string   `json:"plugin_name,omitempty"`
	SkillName   string   `json:"skill_name,omitempty"`
	ToolCount   int      `json:"tool_count"`
	ReadOnly    bool     `json:"read_only,omitempty"`
	Repos       []string `json:"repos,omitempty"`
	Files       []string `json:"files,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	HasUI       bool     `json:"has_ui,omitempty"`
}

// ToolDef describes one callable tool inside a Skill Pack.
type ToolDef struct {
	ID           string         `json:"id"` // <pack>.<tool>
	Pack         string         `json:"pack"`
	Name         string         `json:"name"` // local name inside pack
	Description  string         `json:"description,omitempty"`
	Effect       ToolEffect     `json:"effect"` // query | mutation
	Destructive  bool           `json:"destructive,omitempty"`
	Internet     bool           `json:"internet,omitempty"`
	InputSchema  map[string]any `json:"input_schema,omitempty"`
	OutputSchema map[string]any `json:"output_schema,omitempty"`
	HTTPMethod   string         `json:"http_method,omitempty"`
	HTTPPath     string         `json:"http_path,omitempty"`
	BaseURL      string         `json:"base_url,omitempty"`
	GQLOp        string         `json:"gql_op,omitempty"`
	GQLField     string         `json:"gql_field,omitempty"`
	RemoteName   string         `json:"remote_name,omitempty"`
}

// Provider defines how to authenticate outbound requests for a service.
type Provider struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	AuthMethod   string   `json:"auth_method"` // 1password | oauth2
	AllowedHosts []string `json:"allowed_hosts"`
	Placement    string   `json:"placement"` // bearer | header:<name> | query:<name> | basic
	HealthURL    string   `json:"health_url,omitempty"`
	OAuthAuthURL string   `json:"oauth_auth_url,omitempty"`
	OAuthTokURL  string   `json:"oauth_token_url,omitempty"`
	OAuthScopes  []string `json:"oauth_scopes,omitempty"`
	CreatedAt    string   `json:"created_at,omitempty"`
}

// Account is a reusable credential binding referencing 1Password (op://...) or OAuth tokens.
type Account struct {
	ID         string `json:"id"` // e.g. github:personal
	ProviderID string `json:"provider_id"`
	Label      string `json:"label"`
	OPRef      string `json:"op_ref,omitempty"`
	Status     string `json:"status,omitempty"` // healthy | unverified | error
	LastError  string `json:"last_error,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// SessionGrant defines a named narrowing profile attached via --grant to fleet_spawn / fleet session.
type SessionGrant struct {
	ID              string            `json:"id"`
	Description     string            `json:"description,omitempty"`
	Packs           []string          `json:"packs,omitempty"`
	Effects         []string          `json:"effects,omitempty"` // query | mutation
	ToolsAllow      []string          `json:"tools_allow,omitempty"`
	ToolsDeny       []string          `json:"tools_deny,omitempty"`
	AccountOverride map[string]string `json:"account_overrides,omitempty"`
	AllowCodeExec   bool              `json:"allow_code_exec"`
	ApprovalMode    string            `json:"approval_mode,omitempty"` // browser | native
	Revoked         bool              `json:"revoked,omitempty"`
	CreatedAt       string            `json:"created_at,omitempty"`
	UpdatedAt       string            `json:"updated_at,omitempty"`
}

// PolicyRule stores one named Cedar policy document managed via UI, CLI, or fleet-policy tools.
type PolicyRule struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Cedar       string `json:"cedar"`
	Source      string `json:"source,omitempty"` // admin | assistant | pack
	Enabled     bool   `json:"enabled"`
	CreatedBy   string `json:"created_by,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// DecisionKind is the three-way outcome of evaluating Cedar (+ optional Jev guard).
type DecisionKind string

const (
	DecisionAllow DecisionKind = "allow"
	DecisionAsk   DecisionKind = "ask"
	DecisionDeny  DecisionKind = "deny"
)

// PolicyDecision explains why a call was allowed, queued for approval, or denied.
type PolicyDecision struct {
	Decision        DecisionKind `json:"decision"`
	MatchedPolicies []string     `json:"matched_policies,omitempty"`
	Reason          string       `json:"reason,omitempty"`
	RequiresJev     bool         `json:"requires_jev,omitempty"`
	JevLabel        string       `json:"jev_label,omitempty"`
	JevProb         float64      `json:"jev_prob,omitempty"`
	WebOnly         bool         `json:"web_only,omitempty"`
}

// JevConfig controls the optional fast risk classifier (typesafe/jev-1.16).
type JevConfig struct {
	Enabled             bool     `json:"enabled"`
	Model               string   `json:"model"`
	GuardedTools        []string `json:"guarded_tools"`
	SafeThreshold       float64  `json:"safe_threshold"`
	SuspiciousThreshold float64  `json:"suspicious_threshold"`
	TimeoutMs           int      `json:"timeout_ms"`
}

// DefaultJevConfig returns the minimal opt-in Jev guard configuration.
func DefaultJevConfig() JevConfig {
	return JevConfig{
		Enabled:             false,
		Model:               "typesafe/jev-1.16",
		GuardedTools:        []string{"fleet.spawn", "fleet.message", "code_exec"},
		SafeThreshold:       0.90,
		SuspiciousThreshold: 0.70,
		TimeoutMs:           1500,
	}
}

// Approval stores a unified HITL approval for assistant, session, or playground callers.
type Approval struct {
	ID            string         `json:"id"`
	PrincipalKind PrincipalKind  `json:"principal_kind"`
	PrincipalID   string         `json:"principal_id"`
	Device        string         `json:"device,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	ChannelID     string         `json:"channel_id,omitempty"`
	TopicID       string         `json:"topic_id,omitempty"`
	RunID         string         `json:"run_id,omitempty"`
	ToolID        string         `json:"tool_id"`
	Pack          string         `json:"pack,omitempty"`
	ArgsJSON      string         `json:"args_json"`
	Summary       string         `json:"summary"`
	Reason        string         `json:"reason,omitempty"`
	MatchedRules  []string       `json:"matched_rules,omitempty"`
	JevLabel      string         `json:"jev_label,omitempty"`
	JevProb       float64        `json:"jev_prob,omitempty"`
	WebOnly       bool           `json:"web_only,omitempty"`
	Status        string         `json:"status"` // pending | approved | denied | consumed | expired
	DecisionNote  string         `json:"decision_note,omitempty"`
	DecidedBy     string         `json:"decided_by,omitempty"`
	GrantScope    string         `json:"grant_scope,omitempty"`
	ResultJSON    string         `json:"result_json,omitempty"`
	ApprovalURL   string         `json:"approval_url,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	CreatedAt     string         `json:"created_at"`
	DecidedAt     string         `json:"decided_at,omitempty"`
}

// AuditEntry records one Tool Plane invocation or policy decision.
type AuditEntry struct {
	ID            int64         `json:"id"`
	PrincipalKind PrincipalKind `json:"principal_kind"`
	PrincipalID   string        `json:"principal_id"`
	Device        string        `json:"device,omitempty"`
	SessionID     string        `json:"session_id,omitempty"`
	Grant         string        `json:"grant,omitempty"`
	ToolID        string        `json:"tool_id"`
	Pack          string        `json:"pack,omitempty"`
	Decision      DecisionKind  `json:"decision"`
	JevLabel      string        `json:"jev_label,omitempty"`
	JevProb       float64       `json:"jev_prob,omitempty"`
	DurationMs    int64         `json:"duration_ms"`
	Error         string        `json:"error,omitempty"`
	CreatedAt     string        `json:"created_at"`
}

// NormalizePackSlug lowercases and trims a pack slug.
func NormalizePackSlug(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// PackVersion records an immutable retained version for a Bundle Pack rollback.
type PackVersion struct {
	PackSlug    string `json:"pack_slug"`
	Version     string `json:"version"`
	SHA256      string `json:"sha256"`
	ManifestRaw string `json:"manifest_raw"`
	CreatedAt   string `json:"created_at"`
}

// ApprovalRequiredError is returned when a tool call requires human approval before executing.
type ApprovalRequiredError struct {
	Approval Approval
}

func (e *ApprovalRequiredError) Error() string {
	return "approval required for " + e.Approval.ToolID
}

// HTTPStatus returns HTTP 202 Accepted for pending approvals.
func (e *ApprovalRequiredError) HTTPStatus() int { return http.StatusAccepted }

// ErrorPayload returns the structured JSON response for pending approvals.
func (e *ApprovalRequiredError) ErrorPayload() map[string]any {
	return map[string]any{
		"status":       "approval_required",
		"request_id":   e.Approval.ID,
		"approval_url": e.Approval.ApprovalURL,
		"tool_id":      e.Approval.ToolID,
		"reason":       e.Approval.Reason,
		"web_only":     e.Approval.WebOnly,
	}
}
