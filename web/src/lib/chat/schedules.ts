import { formatDuration } from './format';
import {
  buildCronFromPreset,
  describeCronExpr,
  formatFutureRelTime,
  formatNextRun,
  parseCronToPreset,
} from './schedulesFormat';
import {
  type CronPresetFrequency,
  type CronPresetOptions,
  type CronPresetState,
  DAY_NAMES_PLURAL,
  DAY_NAMES_SHORT,
  type FilterScheduleItemsOptions,
  type NextRunFormat,
  type NormalizedScheduleItem,
  type NormalizedSchedulesResult,
  type RawBuiltinScheduleRecord,
  type RawNotifyJobRecord,
  type RawTimerRecord,
  type RawWatchRecord,
  SCHEDULE_FILTER_CHIPS,
  type ScheduleFilterChip,
  type ScheduleKind,
  type SchedulesPayload,
} from './schedulesTypes';

export {
  buildCronFromPreset,
  type CronPresetFrequency,
  type CronPresetOptions,
  type CronPresetState,
  DAY_NAMES_PLURAL,
  DAY_NAMES_SHORT,
  describeCronExpr,
  type FilterScheduleItemsOptions,
  formatFutureRelTime,
  formatNextRun,
  type NextRunFormat,
  type NormalizedScheduleItem,
  type NormalizedSchedulesResult,
  parseCronToPreset,
  type RawBuiltinScheduleRecord,
  type RawNotifyJobRecord,
  type RawTimerRecord,
  type RawWatchRecord,
  SCHEDULE_FILTER_CHIPS,
  type ScheduleFilterChip,
  type ScheduleKind,
  type SchedulesPayload,
};

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function formatNotifyScheduleCadence(job: RawNotifyJobRecord) {
  const mode = (job.mode || 'schedule').toLowerCase();
  const sec = job.interval_seconds ?? 0;
  const cad = sec > 0 ? `Every ${formatDuration(sec)}` : 'Scheduled';

  if (mode === 'hybrid') {
    return `Events + ${cad}`;
  }

  return job.always_notify ? `${cad} (summary)` : cad;
}

function formatTimerCadence(t: RawTimerRecord, subkind: string, serverTZAbbr: string) {
  if (subkind === 'cron') {
    return describeCronExpr(t.cron_expr, serverTZAbbr);
  }

  if (subkind === 'once') {
    return 'One-shot';
  }

  if ((t.interval_seconds ?? 0) > 0) {
    return `Every ${formatDuration(t.interval_seconds)}`;
  }

  return 'Scheduled';
}

function orStr(val: string | undefined, fallback = '') {
  return val || fallback;
}

function orNum(val: number | undefined, fallback = 0) {
  return val ?? fallback;
}

function normalizeTimerItem(t: RawTimerRecord, serverTZAbbr: string) {
  const subkind = orStr(t.schedule_kind, 'interval').toLowerCase();

  return {
    kind: 'timer',
    subkind,
    id: t.id,
    title: orStr(t.name, t.id),
    description: orStr(t.prompt),
    channel_id: orStr(t.channel_id, 'general'),
    topic_id: orStr(t.topic_id),
    topic_slug: orStr(t.topic_slug),
    topic_title: orStr(t.topic_title),
    enabled: Boolean(t.enabled),
    next_run_at: orStr(t.next_run_at),
    last_run_at: orStr(t.last_run_at),
    updated_at: orStr(t.updated_at, orStr(t.created_at)),
    run_count: orNum(t.run_count),
    max_runs: orNum(t.max_runs),
    expires_at: orStr(t.expires_at),
    model: orStr(t.model),
    cron_expr: orStr(t.cron_expr),
    interval_seconds: orNum(t.interval_seconds),
    fire_at: orStr(t.fire_at),
    cadence: formatTimerCadence(t, subkind, serverTZAbbr),
    raw: t,
  } satisfies NormalizedScheduleItem;
}

function normalizeNotifyJobItem(j: RawNotifyJobRecord) {
  const status = orStr(j.status, 'active').toLowerCase();

  return {
    kind: 'notify_job',
    subkind: orStr(j.mode, 'schedule').toLowerCase(),
    id: j.id,
    title: orStr(j.title, j.id),
    description: orStr(j.description),
    channel_id: orStr(j.channel_id, 'general'),
    topic_id: orStr(j.topic_id),
    topic_slug: '',
    topic_title: '',
    enabled: status === 'active',
    status,
    next_run_at: orStr(j.next_check_at),
    last_run_at: orStr(j.last_checked_at, orStr(j.last_matched_at)),
    updated_at: orStr(j.updated_at, orStr(j.created_at)),
    run_count: orNum(j.trigger_count),
    max_runs: 0,
    expires_at: orStr(j.expires_at),
    model: '',
    cron_expr: '',
    interval_seconds: orNum(j.interval_seconds),
    priority: orStr(j.priority, 'normal'),
    always_notify: Boolean(j.always_notify),
    indefinite: Boolean(j.indefinite),
    match_query: orStr(j.match_query),
    evaluator: orStr(j.evaluator),
    debounce_seconds: orNum(j.debounce_seconds),
    auto_complete: Boolean(j.auto_complete),
    cadence: formatNotifyScheduleCadence(j),
    raw: j,
  } satisfies NormalizedScheduleItem;
}

function formatEventRuleCadence(j: RawNotifyJobRecord) {
  const cadenceParts = ['Event rule'];

  if (j.evaluator) {
    cadenceParts.push(j.evaluator);
  }

  if (orNum(j.debounce_seconds) > 0) {
    cadenceParts.push(`debounce ${j.debounce_seconds}s`);
  }

  return cadenceParts.join(' · ');
}

function normalizeEventRuleItem(j: RawNotifyJobRecord) {
  const status = orStr(j.status, 'active').toLowerCase();

  return {
    kind: 'event_rule',
    subkind: orStr(j.evaluator, orStr(j.routing_action, 'event')).toLowerCase(),
    id: j.id,
    title: orStr(j.title, j.id),
    description: orStr(j.description),
    channel_id: orStr(j.channel_id, 'general'),
    topic_id: orStr(j.topic_id),
    topic_slug: '',
    topic_title: '',
    enabled: status === 'active',
    status,
    next_run_at: '',
    last_run_at: orStr(j.last_matched_at),
    updated_at: orStr(j.updated_at, orStr(j.created_at)),
    run_count: orNum(j.trigger_count),
    max_runs: j.auto_complete ? 1 : 0,
    expires_at: orStr(j.expires_at),
    model: '',
    cron_expr: '',
    interval_seconds: 0,
    priority: orStr(j.priority, 'normal'),
    match_query: orStr(j.match_query),
    evaluator: orStr(j.evaluator),
    debounce_seconds: orNum(j.debounce_seconds),
    auto_complete: Boolean(j.auto_complete),
    cadence: formatEventRuleCadence(j),
    raw: j,
  } satisfies NormalizedScheduleItem;
}

function normalizeWatchItem(w: RawWatchRecord) {
  const evList =
    isArrayOf(w.events) && w.events.length > 0 ? w.events.join(', ') : 'waiting, idle, closed';

  const targetLabel = w.target_name || w.target_session || w.target_device || w.id;

  return {
    kind: 'watch',
    subkind: w.once ? 'once' : 'watch',
    id: w.id,
    title: `Watch: ${targetLabel}`,
    description: `Events: ${evList}${w.target_session ? ` (session ${w.target_session})` : ''}`,
    channel_id: w.channel_id || 'general',
    topic_id: w.topic_id || '',
    topic_slug: '',
    topic_title: '',
    enabled: true,
    status: 'active',
    next_run_at: '',
    last_run_at: w.updated_at || w.created_at || '',
    updated_at: w.updated_at || w.created_at || '',
    run_count: 0,
    max_runs: w.once ? 1 : 0,
    expires_at: '',
    model: '',
    cron_expr: '',
    interval_seconds: 0,
    cadence: w.once ? 'One-shot session watch' : 'Continuous session watch',
    raw: w,
  } satisfies NormalizedScheduleItem;
}

function normalizeBuiltinItem(b: RawBuiltinScheduleRecord) {
  return {
    kind: 'builtin',
    subkind: (b.kind || 'builtin').toLowerCase(),
    id: b.id,
    title: b.name || b.id,
    description: b.description || '',
    channel_id: b.channel_id || 'general',
    topic_id: '',
    topic_slug: '',
    topic_title: '',
    enabled: b.enabled !== false,
    next_run_at: b.next_run_at || '',
    last_run_at: b.last_run_at || '',
    updated_at: '',
    run_count: 0,
    max_runs: 0,
    expires_at: '',
    model: '',
    cron_expr: '',
    interval_seconds: b.interval_seconds ?? 0,
    timezone: b.timezone || '',
    settings_tab: b.settings_tab || 'general',
    cadence: b.schedule_label || 'Built-in',
    raw: b,
  } satisfies NormalizedScheduleItem;
}

function pushNormalizedItem(
  item: NormalizedScheduleItem,
  active: NormalizedScheduleItem[],
  inactive: NormalizedScheduleItem[]
) {
  if (item.enabled) {
    active.push(item);
  } else {
    inactive.push(item);
  }
}

function compareActiveSchedules(a: NormalizedScheduleItem, b: NormalizedScheduleItem) {
  const aMs = a.next_run_at ? Date.parse(a.next_run_at) : Number.NaN;
  const bMs = b.next_run_at ? Date.parse(b.next_run_at) : Number.NaN;
  const aValid = Number.isFinite(aMs);
  const bValid = Number.isFinite(bMs);

  if (aValid && bValid && aMs !== bMs) {
    return aMs - bMs;
  }

  if (aValid !== bValid) {
    return aValid ? -1 : 1;
  }

  return a.title.localeCompare(b.title);
}

function compareInactiveSchedules(a: NormalizedScheduleItem, b: NormalizedScheduleItem) {
  const tA = a.updated_at || a.last_run_at || '';
  const tB = b.updated_at || b.last_run_at || '';

  if (tA !== tB) {
    return tB.localeCompare(tA);
  }

  return a.title.localeCompare(b.title);
}

function appendNormalizedGroup<T>(
  rawList: readonly (T | null | undefined)[] | undefined,
  normalize: (raw: T) => NormalizedScheduleItem,
  active: NormalizedScheduleItem[],
  inactive: NormalizedScheduleItem[]
) {
  for (const raw of isArrayOf(rawList) ? rawList : []) {
    if (raw) {
      pushNormalizedItem(normalize(raw), active, inactive);
    }
  }
}

/**
 * Normalize /v1/assistant/schedules payload into sorted active and inactive job lists.
 */
export function normalizeScheduleItems(payload: SchedulesPayload | null | undefined) {
  const src: SchedulesPayload = payload || {};
  const serverTZAbbr = (src.server_tz_abbr || '').trim();
  const active: NormalizedScheduleItem[] = [];
  const inactive: NormalizedScheduleItem[] = [];

  appendNormalizedGroup(src.timers, (t) => normalizeTimerItem(t, serverTZAbbr), active, inactive);
  appendNormalizedGroup(src.notify_jobs, normalizeNotifyJobItem, active, inactive);
  appendNormalizedGroup(src.event_rules, normalizeEventRuleItem, active, inactive);
  appendNormalizedGroup(src.watches, normalizeWatchItem, active, inactive);
  appendNormalizedGroup(src.builtin, normalizeBuiltinItem, active, inactive);

  active.sort(compareActiveSchedules);
  inactive.sort(compareInactiveSchedules);

  return { active, inactive } satisfies NormalizedSchedulesResult;
}

/**
 * Filter normalized schedule items by category chip ("all" | "timer" | "notify_job" | "event_rule" | "watch" | "builtin") and query string.
 */
export function filterScheduleItems<T extends NormalizedScheduleItem>(
  items: readonly T[] | null | undefined,
  { kindFilter = 'all', query = '' }: FilterScheduleItemsOptions = {}
) {
  const list = isArrayOf(items) ? items : [];
  const k = kindFilter.toLowerCase();
  const q = query.trim().toLowerCase();

  return list.filter((item) => {
    if (k !== 'all' && item.kind !== k) {
      return false;
    }

    if (!q) {
      return true;
    }

    return [
      item.title,
      item.description,
      item.channel_id,
      item.topic_slug,
      item.topic_title,
      item.cadence,
      item.cron_expr,
      item.match_query,
      item.evaluator,
    ].some((v) => (v || '').toLowerCase().includes(q));
  });
}

/**
 * Format a short composer prefill string referencing a scheduled job for "Ask in Chat".
 */
export function formatAskAboutJobPrompt(item: Partial<NormalizedScheduleItem> | null | undefined) {
  const it = item || {};
  const parts = [`schedule=${it.cadence || 'scheduled'}`];

  if (it.cron_expr) {
    parts.push(`cron="${it.cron_expr}"`);
  }

  parts.push(`channel=#${it.channel_id || 'general'}`);

  if (it.next_run_at) {
    const nextInfo = formatNextRun(it.next_run_at);

    if (nextInfo.primary && nextInfo.primary !== '—') {
      parts.push(`next=${nextInfo.primary}`);
    }
  }

  return `Regarding scheduled job "${it.title || it.id}" (id=${it.id}, ${parts.join(', ')}): `;
}

/**
 * Format an ISO timestamp into a local `datetime-local` input value.
 */
export function toDatetimeLocalValue(isoStr: string | null | undefined) {
  if (!isoStr) {
    return '';
  }

  const ms = Date.parse(isoStr);

  if (Number.isNaN(ms)) {
    return '';
  }

  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');

  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/**
 * Compute concise badge label for a normalized schedule item.
 */
export function kindBadgeLabel(
  item: Pick<NormalizedScheduleItem, 'kind' | 'subkind' | 'evaluator'>
) {
  if (item.kind === 'timer') {
    if (item.subkind === 'cron') {
      return 'Cron';
    }

    if (item.subkind === 'once') {
      return 'One-shot';
    }

    return 'Interval';
  }

  if (item.kind === 'notify_job') {
    return item.subkind === 'hybrid' ? 'Hybrid Notify' : 'Notify';
  }

  if (item.kind === 'event_rule') {
    return item.evaluator ? `Rule (${item.evaluator})` : 'Event Rule';
  }

  if (item.kind === 'watch') {
    return item.subkind === 'once' ? 'Watch (1x)' : 'Watch';
  }

  return 'Built-in';
}

/**
 * Compute status dot CSS class for a schedule item.
 */
export function scheduleDotClass(
  item: Pick<NormalizedScheduleItem, 'enabled' | 'kind' | 'priority'>
) {
  if (!item.enabled) {
    return 'topic-dot topic-dot-archived';
  }

  if (item.kind === 'notify_job' && item.priority === 'urgent') {
    return 'topic-dot topic-dot-needs';
  }

  return 'topic-dot topic-dot-open';
}
