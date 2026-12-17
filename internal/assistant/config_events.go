package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// EventProactiveConfig controls scheduled briefings, actionable agent states, and triage notes.
type EventProactiveConfig struct {
	DigestEnabled *bool    `json:"digest_enabled,omitempty"`
	DigestTimes   []string `json:"digest_times,omitempty"`
	DigestPing    *bool    `json:"digest_ping,omitempty"`
	TriageNotes   string   `json:"triage_notes,omitempty"`
	// AgentNotifyStates lists agent.transition target states that wake chat/triage by default
	// (valid: working, idle, waiting_permission, waiting_question, waiting_process, closed;
	// default: idle, waiting_permission, waiting_question).
	AgentNotifyStates []string `json:"agent_notify_states"`
}

// InboxSourceConfig configures one push webhook source received via AWS HTTP API v2 -> SQS.
type InboxSourceConfig struct {
	Kind               string `json:"kind,omitempty"` // "" (generic) | plugin_webhook
	PluginName         string `json:"plugin_name,omitempty"`
	Enabled            *bool  `json:"enabled,omitempty"`
	WebhookSecretOPRef string `json:"webhook_secret_op_ref,omitempty"`
	AllowUnsigned      bool   `json:"allow_unsigned,omitempty"`
	ForwardURL         string `json:"forward_url,omitempty"`
	ForwardOnly        bool   `json:"forward_only,omitempty"`
	DefaultChannel     string `json:"default_channel,omitempty"`
}

// PullSourceConfig configures one scheduled outbound pull event adapter.
type PullSourceConfig struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"` // http_json | plugin_pull | rss | assistant
	PluginName      string `json:"plugin_name,omitempty"`
	Enabled         *bool  `json:"enabled,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	TokenOPRef      string `json:"token_op_ref,omitempty"`
	URL             string `json:"url,omitempty"`
	DefaultChannel  string `json:"default_channel,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
}

// EventInboxConfig configures the AWS SQS webhook consumer and scheduled pull adapters.
type EventInboxConfig struct {
	Enabled           bool                         `json:"enabled"`
	SQSQueueURL       string                       `json:"sqs_queue_url,omitempty"`
	AWSRegion         string                       `json:"aws_region,omitempty"`
	AWSAccessKeyOPRef string                       `json:"aws_access_key_op_ref,omitempty"`
	AWSSecretKeyOPRef string                       `json:"aws_secret_key_op_ref,omitempty"`
	PollWaitSeconds   int                          `json:"poll_wait_seconds,omitempty"`
	Sources           map[string]InboxSourceConfig `json:"sources,omitempty"`
	PullSources       []PullSourceConfig           `json:"pull_sources,omitempty"`
}

// ChannelAlertPolicy controls per-channel Discord notification loudness (via flags: 4096) and System-1 hints.
type ChannelAlertPolicy struct {
	DiscordPing           string `json:"discord_ping,omitempty"`   // opt_in | smart | always | action_only | urgent_only | never
	ChannelNotify         string `json:"channel_notify,omitempty"` // smart | silent | loud | off
	AllowQuietHoursBypass *bool  `json:"allow_quiet_hours_bypass,omitempty"`
	MentionOnUrgent       *bool  `json:"mention_on_urgent,omitempty"`
	Notes                 string `json:"notes,omitempty"`
}

const (
	// DefaultReadReceiptGraceSeconds is how long outbound notifications wait for a Web Console read receipt when a viewer is active.
	DefaultReadReceiptGraceSeconds = 3
	// MaxReadReceiptGraceSeconds caps the read receipt grace window.
	MaxReadReceiptGraceSeconds = 30
)

// AlertingConfig configures adaptive per-channel Discord ping and notification gating.
type AlertingConfig struct {
	SmartPingGate           *bool                         `json:"smart_ping_gate,omitempty"`
	ReadReceiptGraceSeconds *int                          `json:"read_receipt_grace_seconds,omitempty"`
	DefaultPolicy           ChannelAlertPolicy            `json:"default_policy,omitzero"`
	ChannelPolicies         map[string]ChannelAlertPolicy `json:"channel_policies,omitempty"`
}

// EventChannelRoute maps matching inbound events to a target Fleet assistant channel.
type EventChannelRoute struct {
	EventPrefix string `json:"event_prefix,omitempty"`
	Source      string `json:"source,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Repo        string `json:"repo,omitempty"`
	ChannelID   string `json:"channel_id"`
}

// EventsConfig controls the unified assistant event router, smart System-1 triage, quiet hours, proactive batching, and SQS inbox.
type EventsConfig struct {
	Enabled                   *bool                `json:"enabled,omitempty"`
	QuietHoursStart           string               `json:"quiet_hours_start,omitempty"`
	QuietHoursEnd             string               `json:"quiet_hours_end,omitempty"`
	Timezone                  string               `json:"timezone,omitempty"`
	WaitingDwellMinutes       int                  `json:"waiting_dwell_minutes,omitempty"`
	EscalationCooldownMinutes int                  `json:"escalation_cooldown_minutes,omitempty"`
	TrustRules                []EventTrustRule     `json:"trust_rules,omitempty"`
	IngressRules              []EventIngressRule   `json:"ingress_rules,omitempty"`
	Triage                    EventTriageConfig    `json:"triage,omitzero"`
	Proactive                 EventProactiveConfig `json:"proactive,omitzero"`
	Alerting                  AlertingConfig       `json:"alerting,omitzero"`
	Inbox                     EventInboxConfig     `json:"inbox,omitzero"`
	ChannelRoutes             []EventChannelRoute  `json:"channel_routes,omitempty"`
}

var validAgentNotifyStates = []string{
	"working",
	"idle",
	"waiting_permission",
	"waiting_question",
	"waiting_process",
	"closed",
}

func defaultAgentNotifyStates() []string {
	return []string{"idle", "waiting_permission", "waiting_question"}
}

func normalizeAgentNotifyStates(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		clean := strings.ToLower(strings.TrimSpace(s))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func agentNotifyStateEnabled(p EventProactiveConfig, state string) bool {
	clean := strings.ToLower(strings.TrimSpace(state))
	if clean == "" {
		return false
	}
	states := p.AgentNotifyStates
	if states == nil {
		states = defaultAgentNotifyStates()
	}
	for _, st := range states {
		if strings.EqualFold(strings.TrimSpace(st), clean) {
			return true
		}
	}
	return false
}

func defaultProactiveDigestTimes() []string {
	return []string{"08:30", "17:30"}
}

// DefaultEventProactiveConfig returns default settings for briefings and triage notes.
func DefaultEventProactiveConfig() EventProactiveConfig {
	digest := true
	digestPing := false
	return EventProactiveConfig{
		DigestEnabled:     &digest,
		DigestTimes:       defaultProactiveDigestTimes(),
		DigestPing:        &digestPing,
		AgentNotifyStates: defaultAgentNotifyStates(),
	}
}

// ParseSQSRegion extracts the AWS region from an SQS queue URL host (e.g. sqs.us-east-2.amazonaws.com).
func ParseSQSRegion(queueURL string) string {
	u, err := url.Parse(strings.TrimSpace(queueURL))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasPrefix(host, "sqs.") {
		return ""
	}
	for _, suffix := range []string{".amazonaws.com", ".amazonaws.com.cn", ".api.aws"} {
		if strings.HasSuffix(host, suffix) {
			reg := strings.TrimSuffix(strings.TrimPrefix(host, "sqs."), suffix)
			if reg != "" && !strings.Contains(reg, ".") {
				return reg
			}
		}
	}
	return ""
}

// DefaultEventInboxConfig returns default settings for the SQS webhook inbox and scheduled pullers.
func DefaultEventInboxConfig() EventInboxConfig {
	return EventInboxConfig{
		PollWaitSeconds: DefaultInboxPollWaitSeconds,
	}
}

// DefaultAlertingConfig returns default smart alerting and per-channel notification settings.
func DefaultAlertingConfig() AlertingConfig {
	on := true
	off := false
	grace := DefaultReadReceiptGraceSeconds
	return AlertingConfig{
		SmartPingGate:           &on,
		ReadReceiptGraceSeconds: &grace,
		DefaultPolicy: ChannelAlertPolicy{
			DiscordPing:           "opt_in",
			ChannelNotify:         "smart",
			AllowQuietHoursBypass: &off,
			MentionOnUrgent:       &on,
		},
	}
}

func cloneIntPtr(src, fallback *int) *int {
	if src == nil {
		if fallback == nil {
			return nil
		}
		v := *fallback
		return &v
	}
	v := *src
	return &v
}

// DefaultEventsConfig returns default settings for the unified assistant event router.
func DefaultEventsConfig() EventsConfig {
	on := true
	return EventsConfig{
		Enabled:                   &on,
		QuietHoursStart:           "23:00",
		QuietHoursEnd:             "07:00",
		Timezone:                  "Local",
		WaitingDwellMinutes:       DefaultEventsWaitingDwellMins,
		EscalationCooldownMinutes: DefaultEventsCooldownMins,
		Triage:                    DefaultEventTriageConfig(),
		Proactive:                 DefaultEventProactiveConfig(),
		Alerting:                  DefaultAlertingConfig(),
		Inbox:                     DefaultEventInboxConfig(),
	}
}

func cloneBoolPtr(src, fallback *bool) *bool {
	if src == nil {
		if fallback == nil {
			return nil
		}
		v := *fallback
		return &v
	}
	v := *src
	return &v
}

func normalizeEventProactiveConfig(p EventProactiveConfig) EventProactiveConfig {
	p.DigestEnabled = cloneBoolPtr(p.DigestEnabled, DefaultEventProactiveConfig().DigestEnabled)
	p.DigestPing = cloneBoolPtr(p.DigestPing, DefaultEventProactiveConfig().DigestPing)
	if p.DigestTimes == nil {
		p.DigestTimes = defaultProactiveDigestTimes()
	} else if len(p.DigestTimes) > 0 {
		p.DigestTimes = normalizeStringList(p.DigestTimes)
	}
	if p.AgentNotifyStates == nil {
		p.AgentNotifyStates = defaultAgentNotifyStates()
	} else {
		p.AgentNotifyStates = normalizeAgentNotifyStates(p.AgentNotifyStates)
	}
	p.TriageNotes = truncateText(strings.TrimSpace(p.TriageNotes), 1000)
	return p
}

func normalizeChannelIDValue(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#")))
}

func isValidAssistantChannelID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func normalizeEventInboxConfig(in EventInboxConfig) EventInboxConfig {
	in.SQSQueueURL = strings.TrimSpace(in.SQSQueueURL)
	in.AWSRegion = cmp.Or(strings.TrimSpace(in.AWSRegion), ParseSQSRegion(in.SQSQueueURL))
	in.AWSAccessKeyOPRef = strings.TrimSpace(in.AWSAccessKeyOPRef)
	in.AWSSecretKeyOPRef = strings.TrimSpace(in.AWSSecretKeyOPRef)
	if in.PollWaitSeconds <= 0 {
		in.PollWaitSeconds = DefaultInboxPollWaitSeconds
	}
	in.PollWaitSeconds = min(max(in.PollWaitSeconds, 1), 20)
	if len(in.Sources) > 0 {
		clean := make(map[string]InboxSourceConfig, len(in.Sources))
		for k, src := range in.Sources {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			src.Kind = strings.ToLower(strings.TrimSpace(src.Kind))
			if ck == "github" && src.Kind == "" {
				continue
			}
			src.PluginName = strings.ToLower(strings.TrimSpace(src.PluginName))
			src.Enabled = cloneBoolPtr(src.Enabled, nil)
			src.WebhookSecretOPRef = strings.TrimSpace(src.WebhookSecretOPRef)
			src.ForwardURL = strings.TrimSpace(src.ForwardURL)
			src.DefaultChannel = strings.TrimSpace(src.DefaultChannel)
			clean[ck] = src
		}
		in.Sources = clean
	}
	if len(in.PullSources) > 0 {
		cleanPull := make([]PullSourceConfig, 0, len(in.PullSources))
		for _, ps := range in.PullSources {
			ps.Name = strings.TrimSpace(ps.Name)
			ps.Kind = strings.ToLower(strings.TrimSpace(ps.Kind))
			if ps.Kind == "github_notifications" {
				continue
			}
			ps.PluginName = strings.ToLower(strings.TrimSpace(ps.PluginName))
			ps.Enabled = cloneBoolPtr(ps.Enabled, nil)
			if ps.IntervalMinutes <= 0 {
				ps.IntervalMinutes = DefaultPullSourceIntervalMinutes
			}
			ps.TokenOPRef = strings.TrimSpace(ps.TokenOPRef)
			ps.URL = strings.TrimSpace(ps.URL)
			ps.DefaultChannel = strings.TrimSpace(ps.DefaultChannel)
			ps.Prompt = strings.TrimSpace(ps.Prompt)
			cleanPull = append(cleanPull, ps)
		}
		in.PullSources = cleanPull
	}
	return in
}

func normalizeChannelAlertPolicy(p ChannelAlertPolicy, isDefault bool, def ChannelAlertPolicy) ChannelAlertPolicy {
	p.DiscordPing = strings.ToLower(strings.TrimSpace(p.DiscordPing))
	p.ChannelNotify = strings.ToLower(strings.TrimSpace(p.ChannelNotify))
	p.Notes = truncateText(strings.TrimSpace(p.Notes), 400)
	if isDefault {
		p.DiscordPing = cmp.Or(p.DiscordPing, def.DiscordPing)
		p.ChannelNotify = cmp.Or(p.ChannelNotify, def.ChannelNotify)
		p.AllowQuietHoursBypass = cloneBoolPtr(p.AllowQuietHoursBypass, def.AllowQuietHoursBypass)
		p.MentionOnUrgent = cloneBoolPtr(p.MentionOnUrgent, def.MentionOnUrgent)
	} else {
		p.AllowQuietHoursBypass = cloneBoolPtr(p.AllowQuietHoursBypass, nil)
		p.MentionOnUrgent = cloneBoolPtr(p.MentionOnUrgent, nil)
	}
	return p
}

func normalizeAlertingConfig(a AlertingConfig) AlertingConfig {
	def := DefaultAlertingConfig()
	a.SmartPingGate = cloneBoolPtr(a.SmartPingGate, def.SmartPingGate)
	a.ReadReceiptGraceSeconds = cloneIntPtr(a.ReadReceiptGraceSeconds, def.ReadReceiptGraceSeconds)
	a.DefaultPolicy = normalizeChannelAlertPolicy(a.DefaultPolicy, true, def.DefaultPolicy)
	if len(a.ChannelPolicies) > 0 {
		clean := make(map[string]ChannelAlertPolicy, len(a.ChannelPolicies))
		for k, pol := range a.ChannelPolicies {
			ck := strings.ToLower(strings.TrimSpace(k))
			if ck == "" {
				continue
			}
			clean[ck] = normalizeChannelAlertPolicy(pol, false, def.DefaultPolicy)
		}
		a.ChannelPolicies = clean
	}
	return a
}

func normalizeEventsConfig(e EventsConfig) EventsConfig {
	def := DefaultEventsConfig()
	e.Enabled = cloneBoolPtr(e.Enabled, def.Enabled)
	e.QuietHoursStart = cmp.Or(strings.TrimSpace(e.QuietHoursStart), def.QuietHoursStart)
	e.QuietHoursEnd = cmp.Or(strings.TrimSpace(e.QuietHoursEnd), def.QuietHoursEnd)
	e.Timezone = cmp.Or(strings.TrimSpace(e.Timezone), def.Timezone)
	if e.WaitingDwellMinutes <= 0 {
		e.WaitingDwellMinutes = def.WaitingDwellMinutes
	}
	if e.EscalationCooldownMinutes <= 0 {
		e.EscalationCooldownMinutes = def.EscalationCooldownMinutes
	}
	e.Triage = normalizeEventTriageConfig(e.Triage)
	e.IngressRules = normalizeIngressRules(e.IngressRules)
	e.Proactive = normalizeEventProactiveConfig(e.Proactive)
	e.Alerting = normalizeAlertingConfig(e.Alerting)
	e.Inbox = normalizeEventInboxConfig(e.Inbox)
	if len(e.ChannelRoutes) > 0 {
		cleanRoutes := make([]EventChannelRoute, 0, len(e.ChannelRoutes))
		for _, r := range e.ChannelRoutes {
			r.EventPrefix = strings.ToLower(strings.TrimSpace(r.EventPrefix))
			r.Source = strings.ToLower(strings.TrimSpace(r.Source))
			r.Subject = strings.ToLower(strings.TrimSpace(r.Subject))
			r.Repo = strings.ToLower(strings.TrimSpace(r.Repo))
			r.ChannelID = normalizeChannelIDValue(r.ChannelID)
			cleanRoutes = append(cleanRoutes, r)
		}
		e.ChannelRoutes = cleanRoutes
	}
	return e
}

func copyEventsConfig(e EventsConfig) EventsConfig {
	cp := normalizeEventsConfig(e)
	if cp.Proactive.DigestTimes != nil {
		cp.Proactive.DigestTimes = slices.Clone(cp.Proactive.DigestTimes)
	}
	if cp.Proactive.AgentNotifyStates != nil {
		cp.Proactive.AgentNotifyStates = slices.Clone(cp.Proactive.AgentNotifyStates)
	}
	if len(cp.Alerting.ChannelPolicies) > 0 {
		cp.Alerting.ChannelPolicies = maps.Clone(cp.Alerting.ChannelPolicies)
	}
	if len(cp.Inbox.Sources) > 0 {
		cp.Inbox.Sources = maps.Clone(cp.Inbox.Sources)
	}
	if len(cp.Inbox.PullSources) > 0 {
		cp.Inbox.PullSources = slices.Clone(cp.Inbox.PullSources)
	}
	if len(cp.ChannelRoutes) > 0 {
		cp.ChannelRoutes = slices.Clone(cp.ChannelRoutes)
	}
	cp.IngressRules = cloneIngressRules(cp.IngressRules)
	return cp
}

func parseHHMM(raw string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(parts[0])
	mm, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func validateInboxQueueURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return newErr("events.inbox.sqs_queue_url must be a valid URL", http.StatusBadRequest)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return newErr("events.inbox.sqs_queue_url must use https://", http.StatusBadRequest)
	}
	if ParseSQSRegion(raw) == "" {
		return newErr("events.inbox.sqs_queue_url must target an AWS SQS hostname (sqs.<region>.amazonaws.com)", http.StatusBadRequest)
	}
	return nil
}

func validateOPRefOptional(ref, field string) error {
	if strings.TrimSpace(ref) == "" {
		return nil
	}
	if !strings.HasPrefix(strings.TrimSpace(ref), "op://") {
		return newErr(fmt.Sprintf("%s must start with op://", field), http.StatusBadRequest)
	}
	return nil
}

func validateEventInboxConfig(in EventInboxConfig) error {
	if in.Enabled {
		if err := validateInboxQueueURL(in.SQSQueueURL); err != nil {
			return err
		}
		if strings.TrimSpace(in.AWSRegion) == "" {
			return newErr("events.inbox.aws_region is required when inbox is enabled", http.StatusBadRequest)
		}
		if !strings.HasPrefix(in.AWSAccessKeyOPRef, "op://") || !strings.HasPrefix(in.AWSSecretKeyOPRef, "op://") {
			return newErr("events.inbox.aws_access_key_op_ref and aws_secret_key_op_ref must start with op:// when inbox is enabled", http.StatusBadRequest)
		}
	} else if in.SQSQueueURL != "" {
		if err := validateInboxQueueURL(in.SQSQueueURL); err != nil {
			return err
		}
	}
	if err := validateOPRefOptional(in.AWSAccessKeyOPRef, "events.inbox.aws_access_key_op_ref"); err != nil {
		return err
	}
	if err := validateOPRefOptional(in.AWSSecretKeyOPRef, "events.inbox.aws_secret_key_op_ref"); err != nil {
		return err
	}
	for name, src := range in.Sources {
		if src.Kind != "" && src.Kind != "plugin_webhook" {
			return newErr(fmt.Sprintf("events.inbox.sources[%q].kind %q must be plugin_webhook or empty", name, src.Kind), http.StatusBadRequest)
		}
		if err := validateOPRefOptional(src.WebhookSecretOPRef, fmt.Sprintf("events.inbox.sources[%q].webhook_secret_op_ref", name)); err != nil {
			return err
		}
		if src.ForwardURL != "" {
			if err := validateHTTPURLField(src.ForwardURL, fmt.Sprintf("events.inbox.sources[%q].forward_url", name)); err != nil {
				return err
			}
			if !isLoopbackURL(src.ForwardURL) {
				return newErr(fmt.Sprintf("events.inbox.sources[%q].forward_url must target loopback", name), http.StatusBadRequest)
			}
		} else if src.ForwardOnly {
			return newErr(fmt.Sprintf("events.inbox.sources[%q].forward_only requires forward_url", name), http.StatusBadRequest)
		}
	}
	seenPull := make(map[string]struct{}, len(in.PullSources))
	for i, ps := range in.PullSources {
		if err := validateInboxPullSource(i, ps, seenPull); err != nil {
			return err
		}
	}
	return nil
}

func validateInboxPullSource(i int, ps PullSourceConfig, seenPull map[string]struct{}) error {
	if ps.Name == "" {
		return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].name is required", i), http.StatusBadRequest)
	}
	key := strings.ToLower(ps.Name)
	if _, dup := seenPull[key]; dup {
		return newErr(fmt.Sprintf("events.inbox.pull_sources duplicate name %q", ps.Name), http.StatusBadRequest)
	}
	seenPull[key] = struct{}{}
	switch ps.Kind {
	case "http_json":
		return validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i))
	case "rss":
		if strings.TrimSpace(ps.URL) == "" {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].url is required for %s", i, ps.Kind), http.StatusBadRequest)
		}
		if err := validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i)); err != nil {
			return err
		}
	case "plugin_pull":
		if err := validateHTTPURLField(ps.URL, fmt.Sprintf("events.inbox.pull_sources[%d].url", i)); err != nil {
			return err
		}
		if !isLoopbackURL(ps.URL) {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].url must target loopback for plugin_pull", i), http.StatusBadRequest)
		}
	case "assistant":
		if strings.TrimSpace(ps.Prompt) == "" {
			return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].prompt is required for assistant", i), http.StatusBadRequest)
		}
	default:
		return newErr(fmt.Sprintf("events.inbox.pull_sources[%d].kind %q must be http_json, plugin_pull, rss, or assistant", i, ps.Kind), http.StatusBadRequest)
	}
	return validateOPRefOptional(ps.TokenOPRef, fmt.Sprintf("events.inbox.pull_sources[%d].token_op_ref", i))
}

func validateEventProactiveConfig(p EventProactiveConfig) error {
	for _, slot := range p.DigestTimes {
		if _, ok := parseHHMM(slot); !ok {
			return newErr(fmt.Sprintf("events.proactive.digest_times entry %q must be HH:MM (00:00-23:59)", slot), http.StatusBadRequest)
		}
	}
	for _, st := range p.AgentNotifyStates {
		if !slices.Contains(validAgentNotifyStates, st) {
			return newErr(fmt.Sprintf("events.proactive.agent_notify_states invalid state %q (expected %s)", st, strings.Join(validAgentNotifyStates, ", ")), http.StatusBadRequest)
		}
	}
	return nil
}

// ValidateEventsConfig validates EventsConfig fields.
func ValidateEventsConfig(e EventsConfig) error {
	e = normalizeEventsConfig(e)
	if _, ok := parseHHMM(e.QuietHoursStart); !ok {
		return newErr(fmt.Sprintf("events.quiet_hours_start %q must be HH:MM (00:00-23:59)", e.QuietHoursStart), http.StatusBadRequest)
	}
	if _, ok := parseHHMM(e.QuietHoursEnd); !ok {
		return newErr(fmt.Sprintf("events.quiet_hours_end %q must be HH:MM (00:00-23:59)", e.QuietHoursEnd), http.StatusBadRequest)
	}
	if !strings.EqualFold(e.Timezone, "Local") && !strings.EqualFold(e.Timezone, "UTC") {
		if _, err := time.LoadLocation(e.Timezone); err != nil {
			return newErr(fmt.Sprintf("invalid events.timezone %q: %v", e.Timezone, err), http.StatusBadRequest)
		}
	}
	if err := validateIngressRulesAndTriage(e); err != nil {
		return err
	}
	if err := validateEventProactiveConfig(e.Proactive); err != nil {
		return err
	}
	if err := validateAlertingConfig(e.Alerting); err != nil {
		return err
	}
	return validateEventInboxConfig(e.Inbox)
}

func validateAlertingConfig(a AlertingConfig) error {
	if a.ReadReceiptGraceSeconds != nil && (*a.ReadReceiptGraceSeconds < 0 || *a.ReadReceiptGraceSeconds > MaxReadReceiptGraceSeconds) {
		return newErr(fmt.Sprintf("events.alerting.read_receipt_grace_seconds must be between 0 and %d", MaxReadReceiptGraceSeconds), http.StatusBadRequest)
	}
	if err := validateChannelAlertPolicy("events.alerting.default_policy", a.DefaultPolicy); err != nil {
		return err
	}
	for chID, pol := range a.ChannelPolicies {
		if err := validateChannelAlertPolicy(fmt.Sprintf("events.alerting.channel_policies[%q]", chID), pol); err != nil {
			return err
		}
	}
	return nil
}

func validateChannelAlertPolicy(prefix string, p ChannelAlertPolicy) error {
	switch p.DiscordPing {
	case "", "opt_in", "smart", "always", "action_only", "urgent_only", "never":
	default:
		return newErr(fmt.Sprintf("%s.discord_ping invalid %q (expected opt_in, smart, always, action_only, urgent_only, or never)", prefix, p.DiscordPing), http.StatusBadRequest)
	}
	switch p.ChannelNotify {
	case "", "smart", "silent", "loud", "off":
	default:
		return newErr(fmt.Sprintf("%s.channel_notify invalid %q (expected smart, silent, loud, or off)", prefix, p.ChannelNotify), http.StatusBadRequest)
	}
	return nil
}
