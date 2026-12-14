package events

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"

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
	streamGHPRTitleRe         = regexp.MustCompile(`(?i)^PR #(\d+)\s+(closed|merged|opened|reopened|updated)\s+\(([^)]+)\)$`)
	streamGHReleaseTitleRe    = regexp.MustCompile(`(?i)^Release\s+(.+?)(?:\s+(?:published|released|created))?\s+\(([^)]+)\)$`)
	streamConventionalPfxRe   = regexp.MustCompile(`(?i)^(?:feat|fix|chore|perf|refactor|docs|test|build|ci|style|revert)(?:\([^)]*\))?!?:\s+`)
	streamMDLinkRe            = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	streamMDHeadingOrBulletRe = regexp.MustCompile(`(?m)^(?:#{1,6}\s+|[-*•]\s+)`)
	streamMultiSpaceRe        = regexp.MustCompile(`\s+`)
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
	repo := resolveStreamRepo(ev.Subject, p)
	repoShort := repo
	if idx := strings.LastIndex(repo, "/"); idx >= 0 && idx+1 < len(repo) {
		repoShort = repo[idx+1:]
	}
	repoPrivate := payloadBool(p, "repo_private")
	eventURL := cmp.Or(payloadStr(p, "url"), payloadStr(p, "html_url"))
	channel := cmp.Or(ev.ChannelHint, payloadStr(p, "channel_id"), payloadStr(p, "channel_name"))
	session := cmp.Or(payloadStr(p, "session_id"))
	if session == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Type)), "agent.") {
		session = strings.TrimSpace(ev.Subject)
	}
	state := cmp.Or(payloadStr(p, "new_state"), payloadStr(p, "state"), payloadStr(p, "status"))
	prNum := cmp.Or(payloadStr(p, "pr_number"), payloadStr(p, "number"))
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
		Branch:      payloadStr(p, "branch"),
		Session:     session,
		Device:      payloadStr(p, "device"),
		Harness:     payloadStr(p, "harness"),
		State:       state,
		OldState:    payloadStr(p, "old_state"),
		CloseReason: payloadStr(p, "close_reason"),
		Title:       strings.TrimSpace(ev.Title),
		Summary:     strings.TrimSpace(ev.Summary),
		URL:         eventURL,
		Text:        strings.Join(textParts, "\n"),
		Visibility:  strings.ToLower(payloadStr(p, "visibility")),
		Tags:        payloadStringSlice(p, "tags"),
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

// ProjectBatch evaluates chronological events, coalesces aggregate-enabled rules within the configured window,
// and returns the final public digest items sorted newest-first.
func (c *CompiledPluginStream) ProjectBatch(evts []Event, now time.Time) []ProjectedStreamItem {
	if c == nil || len(evts) == 0 {
		return []ProjectedStreamItem{}
	}
	ordered := make([]Event, len(evts))
	copy(ordered, evts)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt != ordered[j].CreatedAt {
			return ordered[i].CreatedAt < ordered[j].CreatedAt
		}
		return ordered[i].ID < ordered[j].ID
	})

	type openBucket struct {
		rule     PluginStreamRule
		groupKey string
		firstTS  time.Time
		lastTS   time.Time
		items    []ProjectedStreamItem
	}

	var (
		buckets     = make(map[string]*openBucket)
		bucketOrder []*openBucket
		standalone  []ProjectedStreamItem
	)

	window := time.Duration(c.windowSeconds) * time.Second
	for _, ev := range ordered {
		item, keep, rule := c.Evaluate(ev, now)
		if !keep || rule == nil {
			continue
		}
		if !rule.Aggregate || window <= 0 {
			standalone = append(standalone, item)
			continue
		}
		evTime := parseStreamTimestamp(item.Timestamp, now)
		groupKey := resolveStreamGroupKey(rule.GroupBy, item)
		mapKey := rule.ID + "::" + groupKey
		existing := buckets[mapKey]
		if existing != nil && evTime.Sub(existing.firstTS) <= window {
			existing.lastTS = evTime
			existing.items = append(existing.items, item)
			continue
		}
		if existing != nil {
			standalone = append(standalone, flushAggregateBucket(existing.rule, existing.groupKey, existing.items, c.maxBullets))
		}
		next := &openBucket{
			rule:     *rule,
			groupKey: groupKey,
			firstTS:  evTime,
			lastTS:   evTime,
			items:    []ProjectedStreamItem{item},
		}
		buckets[mapKey] = next
		bucketOrder = append(bucketOrder, next)
	}

	for _, b := range bucketOrder {
		// Only flush the currently active bucket map entry matching pointer b.
		mapKey := b.rule.ID + "::" + b.groupKey
		if buckets[mapKey] == b {
			standalone = append(standalone, flushAggregateBucket(b.rule, b.groupKey, b.items, c.maxBullets))
		}
	}

	sort.Slice(standalone, func(i, j int) bool {
		if standalone[i].Timestamp != standalone[j].Timestamp {
			return standalone[i].Timestamp > standalone[j].Timestamp
		}
		return standalone[i].ID > standalone[j].ID
	})
	return standalone
}

func flushAggregateBucket(rule PluginStreamRule, groupKey string, items []ProjectedStreamItem, maxBullets int) ProjectedStreamItem {
	if len(items) == 1 {
		single := items[0]
		if len(single.EventIDs) == 0 && single.FleetEventID > 0 {
			single.EventIDs = []int64{single.FleetEventID}
		}
		single.Count = 1
		return single
	}
	if maxBullets <= 0 {
		maxBullets = defaultAggregateMaxBullets
	}
	first := items[0]
	newest := items[len(items)-1]
	bullets := make([]string, 0, min(len(items), maxBullets))
	eventIDs := make([]int64, 0, len(items))
	seenBullets := make(map[string]bool, len(items))
	for _, it := range slices.Backward(items) {
		if len(it.EventIDs) > 0 {
			eventIDs = append(eventIDs, it.EventIDs...)
		} else if it.FleetEventID > 0 {
			eventIDs = append(eventIDs, it.FleetEventID)
		}
		if len(it.Bullets) > 0 {
			for _, bLine := range it.Bullets {
				cLine := strings.TrimSpace(bLine)
				if cLine != "" && !seenBullets[cLine] && len(bullets) < maxBullets {
					seenBullets[cLine] = true
					bullets = append(bullets, cLine)
				}
			}
		} else if line := strings.TrimSpace(it.Title); line != "" && !seenBullets[line] && len(bullets) < maxBullets {
			seenBullets[line] = true
			bullets = append(bullets, line)
		}
	}
	slices.Sort(eventIDs)
	aggKey := fmt.Sprintf("%s|%s|%d", rule.ID, groupKey, first.FleetEventID)
	sum := sha256.Sum256([]byte(aggKey))
	id := "stream-agg-" + hex.EncodeToString(sum[:8])
	srcLabel := cmp.Or(newest.DisplaySource, newest.Source)
	title := fmt.Sprintf("%d updates in %s", len(bullets), srcLabel)
	if newest.Title != "" && len(eventIDs) > 1 {
		title = fmt.Sprintf("%s (+%d more)", newest.Title, len(eventIDs)-1)
	}
	summary := ""
	totalCount := max(len(eventIDs), len(items))
	if srcLabel != "" {
		summary = fmt.Sprintf("Aggregated %d events from %s", totalCount, srcLabel)
	}
	return ProjectedStreamItem{
		ID:            id,
		Kind:          newest.Kind,
		RawType:       newest.RawType,
		DisplayLabel:  newest.DisplayLabel,
		DisplaySource: newest.DisplaySource,
		Source:        newest.Source,
		Repo:          newest.Repo,
		Actor:         newest.Actor,
		Subject:       newest.Subject,
		Title:         title,
		Summary:       summary,
		Bullets:       bullets,
		URL:           newest.URL,
		Tags:          newest.Tags,
		RuleID:        rule.ID,
		FleetEventID:  newest.FleetEventID,
		EventIDs:      eventIDs,
		Count:         totalCount,
		Timestamp:     newest.Timestamp,
	}
}

// CoalesceStreamItem merges an incoming projected item into an existing open aggregate bucket within windowSeconds, if any.
func (c *CompiledPluginStream) CoalesceStreamItem(
	existing []ProjectedStreamItem,
	incoming ProjectedStreamItem,
	rule PluginStreamRule,
	now time.Time,
) (ProjectedStreamItem, string) {
	if c == nil || !rule.Aggregate || c.windowSeconds <= 0 {
		return incoming, ""
	}
	window := time.Duration(c.windowSeconds) * time.Second
	groupKey := resolveStreamGroupKey(rule.GroupBy, incoming)
	incTime := parseStreamTimestamp(incoming.Timestamp, now)

	var best *ProjectedStreamItem
	for i := range existing {
		it := &existing[i]
		if it.RuleID != rule.ID || resolveStreamGroupKey(rule.GroupBy, *it) != groupKey {
			continue
		}
		itTime := parseStreamTimestamp(it.Timestamp, now)
		if incTime.Sub(itTime) >= 0 && incTime.Sub(itTime) <= window {
			if best == nil || it.Timestamp > best.Timestamp {
				best = it
			}
		}
	}
	if best == nil {
		return incoming, ""
	}
	prevSeed := *best
	merged := flushAggregateBucket(rule, groupKey, []ProjectedStreamItem{prevSeed, incoming}, c.maxBullets)
	merged.ID = prevSeed.ID
	if !strings.HasPrefix(prevSeed.ID, "stream-agg-") {
		aggKey := fmt.Sprintf("%s|%s|%d", rule.ID, groupKey, prevSeed.FleetEventID)
		sum := sha256.Sum256([]byte(aggKey))
		merged.ID = "stream-agg-" + hex.EncodeToString(sum[:8])
		return merged, prevSeed.ID
	}
	return merged, ""
}

func resolveStreamGroupKey(groupBy string, item ProjectedStreamItem) string {
	switch groupBy {
	case "source":
		return strings.ToLower(cmp.Or(item.DisplaySource, item.Source, "default"))
	case "type":
		return strings.ToLower(cmp.Or(item.RawType, item.Kind, "default"))
	case "repo":
		return strings.ToLower(cmp.Or(item.Repo, item.Source, "default"))
	default:
		return strings.ToLower(cmp.Or(item.Repo, item.Source, item.Kind, "default"))
	}
}

func parseStreamTimestamp(raw string, fallback time.Time) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return ts
		}
	}
	return fallback
}

func formatProjectedStreamItem(ev Event, env StreamEventEnv, cr *compiledPluginRule) ProjectedStreamItem {
	kind := defaultStreamPublicKind(env.Type)
	if cr.rule.PublicKind != "" {
		kind = cr.rule.PublicKind
	}
	displayLabel := streamTypeDisplayLabel(kind)
	displaySource := formatStreamEventSource(env.Source, env.Repo)
	title, summary := formatStreamTitleAndSummary(ev, env, displaySource)

	if v := evalOptionalStreamTemplate(cr.labelTpl, env); v != "" {
		displayLabel = v
	}
	if v := evalOptionalStreamTemplate(cr.sourceTpl, env); v != "" {
		displaySource = v
	}
	if v := evalOptionalStreamTemplate(cr.titleTpl, env); v != "" {
		title = v
	}
	if v := evalOptionalStreamTemplate(cr.summaryTpl, env); v != "" {
		summary = v
	}
	ts := env.CreatedAt
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	id := streamItemID(ev, ts)
	tags := mergeUniqueStreamTags(env.Tags, cr.rule.Tags)
	var eventIDs []int64
	if ev.ID > 0 {
		eventIDs = []int64{ev.ID}
	}
	return ProjectedStreamItem{
		ID:            id,
		Kind:          kind,
		RawType:       env.Type,
		DisplayLabel:  displayLabel,
		DisplaySource: displaySource,
		Source:        cmp.Or(env.Repo, env.Source, "fleet"),
		Repo:          env.Repo,
		RepoPrivate:   env.RepoPrivate,
		Actor:         env.Actor,
		Subject:       env.Subject,
		Title:         cmp.Or(strings.TrimSpace(title), displayLabel),
		Summary:       strings.TrimSpace(summary),
		URL:           env.URL,
		Tags:          tags,
		RuleID:        cr.rule.ID,
		FleetEventID:  ev.ID,
		EventIDs:      eventIDs,
		Count:         1,
		Timestamp:     ts,
	}
}

func streamItemID(ev Event, ts string) string {
	if ev.ID > 0 {
		return "pub-evt-" + strconv.FormatInt(ev.ID, 10)
	}
	if ev.DedupeKey != "" {
		sum := sha256.Sum256([]byte(ev.DedupeKey))
		return "pub-evt-" + hex.EncodeToString(sum[:8])
	}
	sum := sha256.Sum256([]byte(ev.Type + "|" + ev.Source + "|" + ev.Title + "|" + ts))
	return "pub-evt-" + hex.EncodeToString(sum[:8])
}

func defaultStreamPublicKind(evType string) string {
	lower := canonicalGitHubStreamType(evType)
	switch lower {
	case "github.pr.merged", "bigboi.github.pr.merged":
		return "github.pr.merged"
	case "github.release", "github.release.published", "bigboi.github.release":
		return "github.release.published"
	case "bigboi.post.published", "blog.published":
		return "blog.published"
	case "bigboi.thought.posted", "bigboi.bluesky.posted", "bigboi.x.posted", "thought.posted", "bluesky.post", "x.post":
		return "thought.posted"
	case "bigboi.doc.published", "doc.updated":
		return "doc.updated"
	case "bigboi.portfolio.updated", "portfolio.updated":
		return "portfolio.updated"
	case "bigboi.reference.published", "reference.published":
		return "reference.published"
	default:
		return cmp.Or(lower, "external.event")
	}
}

func streamTypeDisplayLabel(kind string) string {
	raw := strings.TrimSpace(kind)
	lower := canonicalGitHubStreamType(raw)
	switch lower {
	case "github.pr.merged", "bigboi.github.pr.merged":
		return "Shipped"
	case "github.release", "github.release.published", "bigboi.github.release":
		return "Release"
	case "github.push", "bigboi.github.push":
		return "Code Update"
	case "thought.posted", "bluesky.post", "x.post", "bigboi.thought.posted", "bigboi.bluesky.posted", "bigboi.x.posted":
		return "Note"
	case "blog.published", "bigboi.post.published":
		return "Blog Post"
	case "doc.updated", "bigboi.doc.published":
		return "Docs"
	case "portfolio.updated", "bigboi.portfolio.updated":
		return "Portfolio"
	case "reference.published", "bigboi.reference.published":
		return "Bookmark"
	case "":
		return "Update"
	}
	switch {
	case strings.HasPrefix(lower, "github.pr.") || strings.HasPrefix(lower, "bigboi.github.pr."):
		return "Pull Request"
	case strings.HasPrefix(lower, "github.release.") || strings.HasPrefix(lower, "bigboi.github.release."):
		return "Release"
	case strings.HasPrefix(lower, "github.issue.") || strings.HasPrefix(lower, "bigboi.github.issue."):
		return "Issue"
	case strings.HasPrefix(lower, "rss."):
		return "Reading"
	case !strings.Contains(raw, "."):
		return capitalizeStreamWord(raw)
	default:
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
		for i, part := range parts {
			parts[i] = capitalizeStreamWord(part)
		}
		return strings.Join(parts, " ")
	}
}

func formatStreamEventSource(rawSource, rawRepo string) string {
	candidate := cmp.Or(strings.TrimSpace(rawRepo), strings.TrimSpace(rawSource))
	if candidate == "" {
		return "Fleet"
	}
	if idx := strings.LastIndex(candidate, "/"); idx >= 0 && idx+1 < len(candidate) {
		return strings.TrimSpace(candidate[idx+1:])
	}
	switch strings.ToLower(candidate) {
	case "bluesky", "pull:bluesky":
		return "Bluesky"
	case "x", "pull:x", "twitter":
		return "X"
	case "github", "github:webhook", "github:notifications":
		return "GitHub"
	case "plugin:big-boi":
		return "Big Boi"
	case "rss":
		return "RSS"
	case "fleet":
		return "Fleet"
	default:
		return candidate
	}
}

func formatStreamTitleAndSummary(ev Event, env StreamEventEnv, displaySource string) (string, string) {
	effType := canonicalGitHubStreamType(env.Type)
	rawTitle := collapseStreamWhitespace(ev.Title)
	rawSummary := strings.TrimSpace(ev.Summary)

	switch {
	case strings.HasPrefix(effType, "github.pr.") || strings.HasPrefix(effType, "bigboi.github.pr."):
		if m := streamGHPRTitleRe.FindStringSubmatch(rawTitle); len(m) == 4 {
			num := m[1]
			verb := strings.ToLower(m[2])
			if effType == "github.pr.merged" || effType == "bigboi.github.pr.merged" || verb == "merged" {
				verb = "Merged"
			} else {
				verb = capitalizeStreamWord(verb)
			}
			headlineSource := cmp.Or(env.PRTitle, rawSummary)
			headline := cleanStreamHeadline(stripStreamConventionalPrefix(headlineSource))
			if headline != "" {
				return headline, fmt.Sprintf("%s PR #%s in %s", verb, num, displaySource)
			}
		}
		title := cleanStreamHeadline(stripStreamConventionalPrefix(cmp.Or(env.PRTitle, rawTitle)))
		return title, cleanStreamSummary(rawSummary, title)

	case strings.HasPrefix(effType, "github.release") || strings.HasPrefix(effType, "bigboi.github.release"):
		title := cleanStreamHeadline(rawTitle)
		if m := streamGHReleaseTitleRe.FindStringSubmatch(rawTitle); len(m) == 3 {
			version := collapseStreamWhitespace(m[1])
			title = fmt.Sprintf("Released %s %s", displaySource, version)
			if strings.HasPrefix(strings.ToLower(version), strings.ToLower(displaySource)) {
				title = "Released " + version
			}
		}
		return title, cleanStreamSummary(rawSummary, title)

	case effType == "bluesky.post" || effType == "x.post" || effType == "thought.posted" || effType == "bigboi.thought.posted" || effType == "bigboi.bluesky.posted" || effType == "bigboi.x.posted":
		cleanTitle := collapseStreamWhitespace(rawTitle)
		cleanSum := cleanStreamSummary(rawSummary, "")
		full := cleanTitle
		if len(cleanSum) > len(cleanTitle) {
			full = cleanSum
		}
		if len(full) <= 160 {
			return full, ""
		}
		head, rest := splitStreamThoughtHeadline(full)
		return head, truncateStreamAtWord(rest, 220)

	default:
		title := cleanStreamHeadline(rawTitle)
		if title == "" {
			title = streamTypeDisplayLabel(effType)
		}
		return title, cleanStreamSummary(rawSummary, title)
	}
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

func stripStreamConventionalPrefix(s string) string {
	trimmed := strings.TrimSpace(s)
	stripped := streamConventionalPfxRe.ReplaceAllString(trimmed, "")
	if stripped == "" {
		return trimmed
	}
	runes := []rune(stripped)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func cleanStreamHeadline(raw string) string {
	s := streamMDLinkRe.ReplaceAllString(raw, "$1")
	s = strings.ReplaceAll(s, "`", "")
	return collapseStreamWhitespace(s)
}

func cleanStreamSummary(raw, headline string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := streamMDLinkRe.ReplaceAllString(raw, "$1")
	s = streamMDHeadingOrBulletRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "`", "")
	s = collapseStreamWhitespace(s)
	if s == "" || strings.EqualFold(s, strings.TrimSpace(headline)) {
		return ""
	}
	return truncateStreamAtWord(s, 220)
}

func splitStreamThoughtHeadline(full string) (string, string) {
	for i := 0; i < len(full) && i <= 120; i++ {
		if (full[i] == '.' || full[i] == '!' || full[i] == '?') && i >= 20 {
			if i+1 == len(full) || full[i+1] == ' ' {
				return strings.TrimSpace(full[:i+1]), strings.TrimSpace(full[i+1:])
			}
		}
	}
	head := truncateStreamAtWord(full, 120)
	if prefix, ok := strings.CutSuffix(head, "..."); ok {
		if len(full) > len(prefix) {
			return head, "..." + strings.TrimSpace(full[len(prefix):])
		}
	}
	return head, ""
}

func truncateStreamAtWord(s string, maxLen int) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) <= maxLen {
		return trimmed
	}
	cut := trimmed[:maxLen]
	if idx := strings.LastIndexByte(cut, ' '); idx > maxLen/2 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, ".,;:- ") + "..."
}

func collapseStreamWhitespace(s string) string {
	return strings.TrimSpace(streamMultiSpaceRe.ReplaceAllString(s, " "))
}

func capitalizeStreamWord(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func mergeUniqueStreamTags(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, t := range list {
			c := strings.TrimSpace(t)
			if c != "" && !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}
