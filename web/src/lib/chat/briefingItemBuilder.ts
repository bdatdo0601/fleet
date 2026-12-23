import { getStringProp, isJsonObject, type JsonValue } from '../decode';
import { normalizeGroupFields } from './briefingGroupNormalize';
import type { BriefingItem } from './briefingGroups';

export function finiteOrZero(raw: JsonValue | undefined) {
  const num = Number(raw ?? 0);

  return Number.isFinite(num) ? num : 0;
}

function nonEmptyArray<T>(arr: T[] | undefined) {
  return Array.isArray(arr) && arr.length > 0 ? arr : undefined;
}

export function decodeLinkedTopics(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    return [];
  }

  return raw.filter(isJsonObject).map((t) => ({
    topic_id: getStringProp(t, 'topic_id'),
    channel_id: getStringProp(t, 'channel_id'),
    slug: getStringProp(t, 'slug'),
    title: getStringProp(t, 'title'),
    status: getStringProp(t, 'status'),
    needs_user: Boolean(t.needs_user),
  }));
}

export interface NormalizeBriefingInput extends Partial<BriefingItem> {
  digest_id: string;
  headline?: string;
  state?: string;
}

function buildBriefingStatus(src: NormalizeBriefingInput, override?: Partial<BriefingItem>) {
  return {
    status: override?.status ?? (src.status || 'open'),
    channel_id: override?.channel_id ?? (src.channel_id || 'general'),
    topic_id: override?.topic_id ?? src.topic_id ?? '',
    topic_slug: override?.topic_slug ?? src.topic_slug ?? '',
    linked_topics: src.linked_topics ?? [],
    attached_sessions: src.attached_sessions,
    hold_until: override?.hold_until ?? src.hold_until ?? '',
    expires_at: src.expires_at ?? '',
    expiry_condition: src.expiry_condition ?? '',
    trusted: src.trusted,
    worker_status: src.worker_status ?? '',
    worker_step: src.worker_step ?? '',
    worker_run_id: src.worker_run_id ?? '',
    actions_taken: nonEmptyArray(src.actions_taken),
    suggested_actions: nonEmptyArray(src.suggested_actions),
  };
}

function buildBriefingWatch(src: NormalizeBriefingInput) {
  return {
    briefing_state: src.briefing_state || src.state || '',
    priority_score: src.priority_score ?? 0,
    priority_reason: src.priority_reason ?? '',
    live_status: src.live_status ?? '',
    watch_condition: src.watch_condition ?? '',
    watch_max_checks: src.watch_max_checks ?? 0,
    next_check_at: src.next_check_at ?? '',
    check_count: src.check_count ?? 0,
  };
}

function buildBriefingMetadata(src: NormalizeBriefingInput) {
  return {
    archetype: src.archetype || undefined,
    card_kind: src.card_kind || undefined,
    attention_kind: src.attention_kind || undefined,
    workstream_key: src.workstream_key || undefined,
    workstream_label: src.workstream_label || undefined,
    goal_title: src.goal_title || undefined,
    due_at: src.due_at || undefined,
    card_blocks: nonEmptyArray(src.card_blocks),
    ui_surface: src.ui_surface ?? undefined,
    ui_surface_rev: src.ui_surface_rev || undefined,
    pinned_fields: nonEmptyArray(src.pinned_fields),
    acknowledged_at: src.acknowledged_at || undefined,
    rolling_key: src.rolling_key || undefined,
  };
}

function buildBriefingBody(src: NormalizeBriefingInput, title: string, subject: string) {
  return {
    subject,
    title,
    brief_line: src.brief_line || title,
    summary: src.summary ?? '',
    suggested_action: src.suggested_action ?? '',
    facts: nonEmptyArray(src.facts),
    open_loops: nonEmptyArray(src.open_loops),
    event_count: src.event_count ?? 0,
    digest_count: src.digest_count ?? 0,
    tracks: nonEmptyArray(src.tracks),
    suggested_links: nonEmptyArray(src.suggested_links),
    entity_keys: nonEmptyArray(src.entity_keys),
    trace_key: src.trace_key ?? '',
    external_links: src.external_links,
    ignore_item_target: src.ignore_item_target ?? '',
    ignore_stream_target: src.ignore_stream_target ?? '',
    ignore_source_target: src.ignore_source_target ?? '',
  };
}

export function buildBriefingItem(
  src: NormalizeBriefingInput,
  defaults: {
    category: string;
    severity: string;
    groupKey: string;
    groupLabel: string;
    urgency: string;
  },
  override?: Partial<BriefingItem>
) {
  const title = src.headline || src.title || src.digest_id;
  const subject = src.subject ?? '';

  const norm = normalizeGroupFields({
    category: src.category || defaults.category,
    title,
    subject,
    groupKey: src.group_key || defaults.groupKey,
    groupLabel: src.group_label || defaults.groupLabel,
  });

  return {
    digest_id: src.digest_id,
    category: norm.category,
    severity: src.severity || defaults.severity,
    group_key: norm.groupKey || defaults.groupKey,
    group_label: norm.groupLabel || defaults.groupLabel,
    urgency: src.urgency || defaults.urgency,
    ...buildBriefingMetadata(src),
    ...buildBriefingBody(src, title, subject),
    ...buildBriefingWatch(src),
    ...buildBriefingStatus(src, override),
  } satisfies BriefingItem;
}
