package events

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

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
