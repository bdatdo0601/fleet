package events

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

const (
	StreamActionAllow = "allow"
	StreamActionMute  = "mute"

	defaultAggregateWindowSeconds = 300
	defaultAggregateMaxBullets    = 5
)

var (
	streamGHPRTitleRe      = regexp.MustCompile(`(?i)^PR #(\d+)\s+(closed|merged|opened|reopened|updated)\s+\(([^)]+)\)$`)
	streamGHReleaseTitleRe = regexp.MustCompile(`(?i)^Release\s+(.+?)(?:\s+(?:published|released|created))?\s+\(([^)]+)\)$`)
)

// StreamEventEnv exposes normalized Fleet bus event fields to expr-lang/expr programs and text/template formatters.
type StreamEventEnv struct {
	ID          int64          `expr:"id"`
	Type        string         `expr:"type"`
	Source      string         `expr:"source"`
	Severity    string         `expr:"severity"`
	Actor       string         `expr:"actor"`
	Subject     string         `expr:"subject"`
	Channel     string         `expr:"channel"`
	Repo        string         `expr:"repo"`
	RepoShort   string         `expr:"repo_short"`
	RepoPrivate bool           `expr:"repo_private"`
	Branch      string         `expr:"branch"`
	Session     string         `expr:"session"`
	Device      string         `expr:"device"`
	Harness     string         `expr:"harness"`
	State       string         `expr:"state"`
	OldState    string         `expr:"old_state"`
	CloseReason string         `expr:"close_reason"`
	Title       string         `expr:"title"`
	Summary     string         `expr:"summary"`
	URL         string         `expr:"url"`
	Text        string         `expr:"text"`
	Visibility  string         `expr:"visibility"`
	Tags        []string       `expr:"tags"`
	Payload     map[string]any `expr:"payload"`
	PRNumber    string         `expr:"pr_number"`
	PRTitle     string         `expr:"pr_title"`
	CreatedAt   string         `expr:"created_at"`
}

// BuildStreamEventEnv constructs the expr evaluation environment for one Fleet bus Event.
func BuildStreamEventEnv(ev Event) StreamEventEnv {
	p := ev.Payload
	if p == nil {
		p = map[string]any{}
	}
	repo := ""
	branch := ""
	session := ""
	device := ""
	harness := ""
	state := ""
	oldState := ""
	prNum := ""
	channel := ev.ChannelHint
	if ev.Entity != nil {
		repo = ev.Entity.Repo
		branch = ev.Entity.Branch
		session = ev.Entity.SessionID
		device = ev.Entity.Device
		harness = ev.Entity.Harness
		state = ev.Entity.State
		oldState = ev.Entity.OldState
		prNum = ev.Entity.PRNumber
		channel = cmp.Or(channel, ev.Entity.ChannelID)
	}
	repo = cmp.Or(repo, resolveStreamRepo(ev.Subject, p))
	repoShort := repo
	if idx := strings.LastIndex(repo, "/"); idx >= 0 && idx+1 < len(repo) {
		repoShort = repo[idx+1:]
	}
	repoPrivate := payloadBool(p, "repo_private") || ev.Visibility == "private"
	eventURL := cmp.Or(ev.URL, payloadStr(p, "url"), payloadStr(p, "html_url"))
	channel = cmp.Or(channel, payloadStr(p, "channel_id"), payloadStr(p, "channel_name"))
	session = cmp.Or(session, payloadStr(p, "session_id"))
	if session == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), "agent.") {
		session = strings.TrimSpace(ev.Subject)
	}
	state = cmp.Or(state, payloadStr(p, "new_state"), payloadStr(p, "state"), payloadStr(p, "status"))
	prNum = cmp.Or(prNum, payloadStr(p, "pr_number"), payloadStr(p, "number"))
	if prNum == "" {
		if m := streamGHPRTitleRe.FindStringSubmatch(strings.TrimSpace(ev.Title)); len(m) == 4 {
			prNum = m[1]
		}
	}
	prTitle := cmp.Or(payloadStr(p, "pr_title"))
	var textParts []string
	for _, s := range []string{ev.Title, ev.Summary, payloadStr(p, "text"), payloadStr(p, "message"), payloadStr(p, "last_assistant")} {
		if c := strings.TrimSpace(s); c != "" {
			textParts = append(textParts, c)
		}
	}
	tags := ev.Tags
	if len(tags) == 0 {
		tags = payloadStringSlice(p, "tags")
	}
	vis := cmp.Or(ev.Visibility, strings.ToLower(payloadStr(p, "visibility")))
	return StreamEventEnv{
		ID:          ev.ID,
		Type:        strings.TrimSpace(ev.Type),
		Source:      strings.TrimSpace(ev.Source),
		Severity:    cmp.Or(strings.TrimSpace(ev.Severity), "info"),
		Actor:       strings.TrimSpace(ev.Actor),
		Subject:     strings.TrimSpace(ev.Subject),
		Channel:     strings.TrimSpace(channel),
		Repo:        repo,
		RepoShort:   repoShort,
		RepoPrivate: repoPrivate,
		Branch:      cmp.Or(branch, payloadStr(p, "branch")),
		Session:     session,
		Device:      cmp.Or(device, payloadStr(p, "device")),
		Harness:     cmp.Or(harness, payloadStr(p, "harness")),
		State:       state,
		OldState:    cmp.Or(oldState, payloadStr(p, "old_state")),
		CloseReason: payloadStr(p, "close_reason"),
		Title:       strings.TrimSpace(ev.Title),
		Summary:     strings.TrimSpace(ev.Summary),
		URL:         eventURL,
		Text:        strings.Join(textParts, "\n"),
		Visibility:  vis,
		Tags:        tags,
		Payload:     p,
		PRNumber:    prNum,
		PRTitle:     prTitle,
		CreatedAt:   strings.TrimSpace(ev.CreatedAt),
	}
}

// CompileEventExpr compiles and type-checks a boolean expr-lang expression over StreamEventEnv.
func CompileEventExpr(raw string) (*vm.Program, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("expression must not be empty")
	}
	return expr.Compile(trimmed, expr.Env(StreamEventEnv{}), expr.AsBool())
}

// EvalEventExpr evaluates a compiled boolean expr program against a Fleet bus Event.
func EvalEventExpr(prog *vm.Program, ev Event) (bool, error) {
	if prog == nil {
		return false, errors.New("compiled expression is nil")
	}
	out, err := expr.Run(prog, BuildStreamEventEnv(ev))
	if err != nil {
		return false, err
	}
	ok, isBool := out.(bool)
	if !isBool {
		return false, fmt.Errorf("expression returned %T instead of bool", out)
	}
	return ok, nil
}

// PluginStreamConfig configures deterministic filtering, muting, burst aggregation, and formatting for a plugin.
type PluginStreamConfig struct {
	ExcludePrivate *bool                  `json:"exclude_private,omitempty"`
	Sources        []string               `json:"sources,omitempty"`
	Rules          []PluginStreamRule     `json:"rules"`
	Mutes          []PluginStreamMute     `json:"mutes,omitempty"`
	Aggregate      *PluginStreamAggregate `json:"aggregate,omitempty"`
}

// PluginStreamRule defines one expr-based allow or mute rule and optional output formatting templates.
type PluginStreamRule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Enabled      *bool    `json:"enabled,omitempty"`
	Priority     int      `json:"priority,omitempty"`
	Action       string   `json:"action"` // allow | mute
	Expr         string   `json:"expr"`
	AllowPrivate bool     `json:"allow_private,omitempty"`
	PublicKind   string   `json:"public_kind,omitempty"`
	Label        string   `json:"label,omitempty"`
	Source       string   `json:"source,omitempty"`
	Title        string   `json:"title,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Aggregate    bool     `json:"aggregate,omitempty"`
	GroupBy      string   `json:"group_by,omitempty"`
	Tags         []string `json:"tags,omitempty"`
}

// IsEnabled reports whether the rule is active (nil defaults to true).
func (r PluginStreamRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// PluginStreamMute suppresses matching events permanently or until a timestamp.
type PluginStreamMute struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Expr      string `json:"expr"`
	Until     string `json:"until,omitempty"`
	Reason    string `json:"reason,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// PluginStreamAggregate configures time-window coalescing for aggregate-enabled rules.
type PluginStreamAggregate struct {
	WindowSeconds int `json:"window_seconds"`
	MaxBullets    int `json:"max_bullets,omitempty"`
}

// ProjectedStreamItem is the deterministic formatted event/digest record delivered to the subscribing plugin.
type ProjectedStreamItem struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	RawType       string   `json:"rawType,omitempty"`
	DisplayLabel  string   `json:"displayLabel,omitempty"`
	DisplaySource string   `json:"displaySource,omitempty"`
	Source        string   `json:"source"`
	Repo          string   `json:"repo,omitempty"`
	RepoPrivate   bool     `json:"repoPrivate,omitempty"`
	Actor         string   `json:"actor,omitempty"`
	Subject       string   `json:"subject,omitempty"`
	Title         string   `json:"title"`
	Summary       string   `json:"summary,omitempty"`
	Bullets       []string `json:"bullets,omitempty"`
	URL           string   `json:"url,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	RuleID        string   `json:"ruleId,omitempty"`
	FleetEventID  int64    `json:"fleetEventId,omitempty"`
	EventIDs      []int64  `json:"eventIds,omitempty"`
	Count         int      `json:"count,omitempty"`
	Timestamp     string   `json:"timestamp"`
}

type compiledPluginRule struct {
	rule       PluginStreamRule
	prog       *vm.Program
	labelTpl   *template.Template
	sourceTpl  *template.Template
	titleTpl   *template.Template
	summaryTpl *template.Template
}

type compiledPluginMute struct {
	mute     PluginStreamMute
	prog     *vm.Program
	hasUntil bool
	until    time.Time
}

// CompiledPluginStream holds pre-compiled expr programs and templates for fast deterministic stream projection.
type CompiledPluginStream struct {
	config         PluginStreamConfig
	excludePrivate bool
	windowSeconds  int
	maxBullets     int
	rules          []compiledPluginRule
	mutes          []compiledPluginMute
}

// NormalizePluginStreamConfig fills default values and preserves deterministic rule ordering.
func NormalizePluginStreamConfig(in PluginStreamConfig) PluginStreamConfig {
	out := in
	excludePriv := true
	if in.ExcludePrivate != nil {
		excludePriv = *in.ExcludePrivate
	}
	out.ExcludePrivate = &excludePriv

	if len(in.Sources) > 0 {
		sources := make([]string, 0, len(in.Sources))
		for _, s := range in.Sources {
			if c := strings.TrimSpace(s); c != "" {
				sources = append(sources, c)
			}
		}
		out.Sources = sources
	}

	rules := make([]PluginStreamRule, 0, len(in.Rules))
	for i, r := range in.Rules {
		r.ID = cmp.Or(strings.TrimSpace(r.ID), fmt.Sprintf("rule-%d", i+1))
		r.Name = cmp.Or(strings.TrimSpace(r.Name), r.ID)
		enabled := r.IsEnabled()
		r.Enabled = &enabled
		r.Action = strings.ToLower(strings.TrimSpace(r.Action))
		r.Expr = strings.TrimSpace(r.Expr)
		r.PublicKind = strings.TrimSpace(r.PublicKind)
		r.Label = strings.TrimSpace(r.Label)
		r.Source = strings.TrimSpace(r.Source)
		r.Title = strings.TrimSpace(r.Title)
		r.Summary = strings.TrimSpace(r.Summary)
		r.GroupBy = strings.ToLower(strings.TrimSpace(r.GroupBy))
		rules = append(rules, r)
	}
	out.Rules = rules

	mutes := make([]PluginStreamMute, 0, len(in.Mutes))
	for i, m := range in.Mutes {
		m.ID = cmp.Or(strings.TrimSpace(m.ID), fmt.Sprintf("mute-%d", i+1))
		m.Name = strings.TrimSpace(m.Name)
		m.Expr = strings.TrimSpace(m.Expr)
		m.Until = strings.TrimSpace(m.Until)
		m.Reason = strings.TrimSpace(m.Reason)
		mutes = append(mutes, m)
	}
	out.Mutes = mutes

	agg := PluginStreamAggregate{
		WindowSeconds: defaultAggregateWindowSeconds,
		MaxBullets:    defaultAggregateMaxBullets,
	}
	if in.Aggregate != nil {
		if in.Aggregate.WindowSeconds > 0 {
			agg.WindowSeconds = in.Aggregate.WindowSeconds
		}
		if in.Aggregate.MaxBullets > 0 {
			agg.MaxBullets = in.Aggregate.MaxBullets
		}
	}
	out.Aggregate = &agg
	return out
}

// CompilePluginStream validates and compiles all expr rules, mutes, and formatting templates in cfg.
func CompilePluginStream(cfg PluginStreamConfig) (*CompiledPluginStream, error) {
	norm := NormalizePluginStreamConfig(cfg)
	compiledRules := make([]compiledPluginRule, 0, len(norm.Rules))
	for i, r := range norm.Rules {
		if r.Action != StreamActionAllow && r.Action != StreamActionMute {
			return nil, fmt.Errorf("stream.rules[%d].action %q must be %q or %q", i, r.Action, StreamActionAllow, StreamActionMute)
		}
		prog, err := CompileEventExpr(r.Expr)
		if err != nil {
			return nil, fmt.Errorf("stream.rules[%d].expr invalid: %w", i, err)
		}
		cr := compiledPluginRule{rule: r, prog: prog}
		if cr.labelTpl, err = compileOptionalStreamTemplate("label", r.Label); err != nil {
			return nil, fmt.Errorf("stream.rules[%d].label invalid: %w", i, err)
		}
		if cr.sourceTpl, err = compileOptionalStreamTemplate("source", r.Source); err != nil {
			return nil, fmt.Errorf("stream.rules[%d].source invalid: %w", i, err)
		}
		if cr.titleTpl, err = compileOptionalStreamTemplate("title", r.Title); err != nil {
			return nil, fmt.Errorf("stream.rules[%d].title invalid: %w", i, err)
		}
		if cr.summaryTpl, err = compileOptionalStreamTemplate("summary", r.Summary); err != nil {
			return nil, fmt.Errorf("stream.rules[%d].summary invalid: %w", i, err)
		}
		compiledRules = append(compiledRules, cr)
	}
	sort.SliceStable(compiledRules, func(i, j int) bool {
		if compiledRules[i].rule.Priority != compiledRules[j].rule.Priority {
			return compiledRules[i].rule.Priority > compiledRules[j].rule.Priority
		}
		return compiledRules[i].rule.ID < compiledRules[j].rule.ID
	})

	compiledMutes := make([]compiledPluginMute, 0, len(norm.Mutes))
	for i, m := range norm.Mutes {
		prog, err := CompileEventExpr(m.Expr)
		if err != nil {
			return nil, fmt.Errorf("stream.mutes[%d].expr invalid: %w", i, err)
		}
		cm := compiledPluginMute{mute: m, prog: prog}
		if m.Until != "" {
			parsed, tErr := time.Parse(time.RFC3339, m.Until)
			if tErr != nil {
				return nil, fmt.Errorf("stream.mutes[%d].until must be RFC3339: %w", i, tErr)
			}
			cm.hasUntil = true
			cm.until = parsed
		}
		compiledMutes = append(compiledMutes, cm)
	}

	return &CompiledPluginStream{
		config:         norm,
		excludePrivate: *norm.ExcludePrivate,
		windowSeconds:  norm.Aggregate.WindowSeconds,
		maxBullets:     norm.Aggregate.MaxBullets,
		rules:          compiledRules,
		mutes:          compiledMutes,
	}, nil
}

// Config returns the normalized stream configuration.
func (c *CompiledPluginStream) Config() PluginStreamConfig {
	return c.config
}

// Evaluate filters and formats a single event against the compiled stream rules and mutes.
func (c *CompiledPluginStream) Evaluate(ev Event, now time.Time) (ProjectedStreamItem, bool, *PluginStreamRule) {
	if c == nil {
		return ProjectedStreamItem{}, false, nil
	}
	if len(c.config.Sources) > 0 {
		if !matchesStreamWildcards(ev.Type, c.config.Sources) && !matchesStreamWildcards(ev.Source, c.config.Sources) {
			return ProjectedStreamItem{}, false, nil
		}
	}
	env := BuildStreamEventEnv(ev)
	for _, cm := range c.mutes {
		if cm.hasUntil && !now.Before(cm.until) {
			continue
		}
		out, err := expr.Run(cm.prog, env)
		if err == nil {
			if matched, ok := out.(bool); ok && matched {
				return ProjectedStreamItem{}, false, nil
			}
		}
	}
	var matched *compiledPluginRule
	for i := range c.rules {
		cr := &c.rules[i]
		if !cr.rule.IsEnabled() {
			continue
		}
		out, err := expr.Run(cr.prog, env)
		if err == nil {
			if ok, isBool := out.(bool); isBool && ok {
				matched = cr
				break
			}
		}
	}
	if matched == nil || matched.rule.Action != StreamActionAllow {
		return ProjectedStreamItem{}, false, nil
	}
	if c.excludePrivate && (env.RepoPrivate || env.Visibility == "private") && !matched.rule.AllowPrivate {
		return ProjectedStreamItem{}, false, nil
	}

	item := formatProjectedStreamItem(ev, env, matched)
	ruleCopy := matched.rule
	return item, true, &ruleCopy
}

func compileOptionalStreamTemplate(name, raw string) (*template.Template, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	return template.New(name).Option("missingkey=zero").Parse(raw)
}

func evalOptionalStreamTemplate(tpl *template.Template, env StreamEventEnv) string {
	if tpl == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, env); err != nil {
		return ""
	}
	return strings.TrimSpace(buf.String())
}

func matchesStreamWildcards(value string, patterns []string) bool {
	norm := strings.ToLower(strings.TrimSpace(value))
	if norm == "" {
		return false
	}
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if pat == "*" {
			return true
		}
		if prefix, hasStar := strings.CutSuffix(pat, "*"); hasStar {
			if strings.HasPrefix(norm, prefix) {
				return true
			}
			continue
		}
		if norm == pat {
			return true
		}
	}
	return false
}

func resolveStreamRepo(subject string, p map[string]any) string {
	if s := payloadStr(p, "repo"); s != "" {
		return s
	}
	trimmed := strings.TrimSpace(subject)
	if strings.HasPrefix(strings.ToLower(trimmed), "github:") {
		rest := trimmed[len("github:"):]
		if idx := strings.IndexAny(rest, "#@"); idx >= 0 {
			rest = rest[:idx]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func payloadStr(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	switch v := p[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case json.Number:
		return strings.TrimSpace(v.String())
	default:
		return ""
	}
}

func payloadBool(p map[string]any, key string) bool {
	if p == nil {
		return false
	}
	v, _ := p[key].(bool)
	return v
}

func payloadStringSlice(p map[string]any, key string) []string {
	if p == nil {
		return nil
	}
	switch raw := p[key].(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}
