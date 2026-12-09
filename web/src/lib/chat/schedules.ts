import { formatDuration } from './format';

export const DAY_NAMES_PLURAL: readonly string[] = [
  'Sundays',
  'Mondays',
  'Tuesdays',
  'Wednesdays',
  'Thursdays',
  'Fridays',
  'Saturdays',
];

export const DAY_NAMES_SHORT: readonly string[] = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];

export type ScheduleKind = 'timer' | 'notify_job' | 'event_rule' | 'watch' | 'builtin';

export interface ScheduleFilterChip {
  readonly id: 'all' | ScheduleKind;
  readonly label: string;
}

export const SCHEDULE_FILTER_CHIPS: readonly ScheduleFilterChip[] = [
  { id: 'all', label: 'All' },
  { id: 'timer', label: 'Timers' },
  { id: 'notify_job', label: 'Notify' },
  { id: 'event_rule', label: 'Rules' },
  { id: 'watch', label: 'Watches' },
  { id: 'builtin', label: 'Built-in' },
];

export interface NextRunFormat {
  primary: string;
  countdown: string;
  overdue: boolean;
  exact: string;
}

export type CronPresetFrequency = 'daily' | 'weekdays' | 'weekly' | 'custom';

export interface CronPresetOptions {
  frequency?: string;
  timeHHMM?: string;
  weekdays?: readonly (number | string)[];
  customCron?: string;
}

export interface CronPresetState {
  frequency: CronPresetFrequency;
  timeHHMM: string;
  weekdays: number[];
  customCron: string;
}

export interface RawTimerRecord {
  id: string;
  name?: string;
  prompt?: string;
  channel_id?: string;
  topic_id?: string;
  topic_slug?: string;
  topic_title?: string;
  schedule_kind?: string;
  enabled?: boolean;
  next_run_at?: string;
  last_run_at?: string;
  updated_at?: string;
  created_at?: string;
  run_count?: number;
  max_runs?: number;
  expires_at?: string;
  model?: string;
  cron_expr?: string;
  interval_seconds?: number;
  fire_at?: string;
}

export interface RawNotifyJobRecord {
  id: string;
  title?: string;
  description?: string;
  mode?: string;
  status?: string;
  channel_id?: string;
  topic_id?: string;
  next_check_at?: string;
  last_checked_at?: string;
  last_matched_at?: string;
  updated_at?: string;
  created_at?: string;
  trigger_count?: number;
  expires_at?: string;
  interval_seconds?: number;
  priority?: string;
  always_notify?: boolean;
  indefinite?: boolean;
  match_query?: string;
  evaluator?: string;
  routing_action?: string;
  debounce_seconds?: number;
  auto_complete?: boolean;
}

export interface RawWatchRecord {
  id: string;
  events?: readonly string[];
  target_name?: string;
  target_session?: string;
  target_device?: string;
  once?: boolean;
  channel_id?: string;
  topic_id?: string;
  updated_at?: string;
  created_at?: string;
}

export interface RawBuiltinScheduleRecord {
  id: string;
  kind?: string;
  name?: string;
  description?: string;
  channel_id?: string;
  enabled?: boolean;
  next_run_at?: string;
  last_run_at?: string;
  interval_seconds?: number;
  timezone?: string;
  settings_tab?: string;
  schedule_label?: string;
}

export interface SchedulesPayload {
  server_timezone?: string;
  server_tz_abbr?: string;
  server_tz_offset?: string;
  timers?: readonly (RawTimerRecord | null | undefined)[];
  notify_jobs?: readonly (RawNotifyJobRecord | null | undefined)[];
  event_rules?: readonly (RawNotifyJobRecord | null | undefined)[];
  watches?: readonly (RawWatchRecord | null | undefined)[];
  builtin?: readonly (RawBuiltinScheduleRecord | null | undefined)[];
  counts?: { total_active?: number };
}

export interface NormalizedScheduleItem {
  kind: ScheduleKind;
  subkind: string;
  id: string;
  title: string;
  description: string;
  channel_id: string;
  topic_id: string;
  topic_slug: string;
  topic_title: string;
  enabled: boolean;
  status?: string;
  next_run_at: string;
  last_run_at: string;
  updated_at: string;
  run_count: number;
  max_runs: number;
  expires_at: string;
  model: string;
  cron_expr: string;
  interval_seconds: number;
  fire_at?: string;
  priority?: string;
  always_notify?: boolean;
  indefinite?: boolean;
  match_query?: string;
  evaluator?: string;
  debounce_seconds?: number;
  auto_complete?: boolean;
  timezone?: string;
  settings_tab?: string;
  cadence: string;
  raw: RawTimerRecord | RawNotifyJobRecord | RawWatchRecord | RawBuiltinScheduleRecord;
}

export interface NormalizedSchedulesResult {
  active: NormalizedScheduleItem[];
  inactive: NormalizedScheduleItem[];
}

export interface FilterScheduleItemsOptions {
  kindFilter?: string;
  query?: string;
}

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function defaultLocalTZAbbr() {
  try {
    const parts = new Intl.DateTimeFormat(undefined, { timeZoneName: 'short' }).formatToParts(
      new Date()
    );

    const tzPart = parts.find((p) => p.type === 'timeZoneName');

    return tzPart ? tzPart.value : '';
  } catch {
    return '';
  }
}

function formatTime12(hour: number, minute: number) {
  const ampm = hour >= 12 ? 'PM' : 'AM';
  const h12 = hour % 12 === 0 ? 12 : hour % 12;

  return `${h12}:${String(minute).padStart(2, '0')} ${ampm}`;
}

function addCronDOWPart(part: string, set: Set<number>) {
  const p = part.trim();

  if (!p) {
    return false;
  }

  if (/^\d+$/.test(p)) {
    const n = Number.parseInt(p, 10);

    if (n < 0 || n > 7) {
      return false;
    }

    set.add(n === 7 ? 0 : n);

    return true;
  }

  const rangeMatch = /^(\d+)-(\d+)$/.exec(p);

  if (!rangeMatch) {
    return false;
  }

  const lo = Number.parseInt(rangeMatch[1], 10);
  const hi = Number.parseInt(rangeMatch[2], 10);

  if (lo < 0 || hi > 7 || lo > hi) {
    return false;
  }

  for (let v = lo; v <= hi; v += 1) {
    set.add(v === 7 ? 0 : v);
  }

  return true;
}

function parseCronDOWList(dowRaw: string) {
  const raw = dowRaw.trim();

  if (!raw || raw === '*') {
    return null;
  }

  const set = new Set<number>();

  for (const part of raw.split(',')) {
    if (!addCronDOWPart(part, set)) {
      return null;
    }
  }

  return Array.from(set).sort((a, b) => a - b);
}

function describeDOWSchedule(dowStr: string, timeStr: string) {
  if (dowStr === '*') {
    return `Daily at ${timeStr}`;
  }

  const days = parseCronDOWList(dowStr);

  if (!days || days.length === 0) {
    return '';
  }

  const joined = days.join(',');

  if (joined === '1,2,3,4,5') {
    return `Weekdays at ${timeStr}`;
  }

  if (joined === '0,6') {
    return `Weekends at ${timeStr}`;
  }

  if (days.length === 1) {
    return `${DAY_NAMES_PLURAL[days[0]]} at ${timeStr}`;
  }

  return `${days.map((d) => DAY_NAMES_SHORT[d]).join(', ')} at ${timeStr}`;
}

function describeFixedTimeCron(minStr: string, hrStr: string, domStr: string, dowStr: string) {
  const m = Number.parseInt(minStr, 10);
  const h = Number.parseInt(hrStr, 10);

  if (m < 0 || m > 59 || h < 0 || h > 23) {
    return '';
  }

  const timeStr = formatTime12(h, m);

  if (domStr === '*') {
    return describeDOWSchedule(dowStr, timeStr);
  }

  if (/^\d+$/.test(domStr) && dowStr === '*') {
    const dom = Number.parseInt(domStr, 10);

    if (dom >= 1 && dom <= 31) {
      return `Monthly on day ${dom} at ${timeStr}`;
    }
  }

  return '';
}

function parseStepField(field: string) {
  const m = /^\*\/(\d+)$/.exec(field);

  if (!m) {
    return 0;
  }

  return Number.parseInt(m[1], 10);
}

function describeHourlyField(minStr: string) {
  const step = parseStepField(minStr);

  if (step > 0) {
    return `Every ${step}m`;
  }

  if (/^\d+$/.test(minStr)) {
    const m = Number.parseInt(minStr, 10);

    return m >= 0 && m <= 59 ? `Hourly at :${String(m).padStart(2, '0')}` : '';
  }

  return '';
}

function describeCronBase(parts: string[]) {
  const [minStr, hrStr, domStr, monStr, dowStr] = parts;
  const wildcardDate = domStr === '*' && monStr === '*' && dowStr === '*';

  if (wildcardDate && hrStr === '*') {
    return describeHourlyField(minStr);
  }

  if (wildcardDate && minStr === '0') {
    const step = parseStepField(hrStr);

    return step > 0 ? `Every ${step}h` : '';
  }

  if (/^\d+$/.test(minStr) && /^\d+$/.test(hrStr) && monStr === '*') {
    return describeFixedTimeCron(minStr, hrStr, domStr, dowStr);
  }

  return '';
}

/**
 * Convert a 5-field cron expression into a concise human-readable schedule label.
 */
export function describeCronExpr(
  cronExpr: string | null | undefined,
  tzAbbr: string = '',
  localTzAbbr: string = defaultLocalTZAbbr()
) {
  const raw = (cronExpr || '').trim();

  if (!raw) {
    return 'Cron';
  }

  const parts = raw.split(/\s+/);

  if (parts.length !== 5) {
    return `Cron: ${raw}`;
  }

  const base = describeCronBase(parts);

  if (!base) {
    return `Cron: ${raw}`;
  }

  const tz = tzAbbr.trim();
  const localTz = localTzAbbr.trim();

  if (
    tz &&
    (!localTz || tz !== localTz) &&
    !base.startsWith('Every ') &&
    !base.startsWith('Hourly')
  ) {
    return `${base} (${tz})`;
  }

  return base;
}

/**
 * Format a future ISO timestamp as a concise relative countdown ("in 2d 23h", "in 14m", "due now").
 */
export function formatFutureRelTime(isoStr: string | null | undefined, nowMs: number = Date.now()) {
  if (!isoStr) {
    return '';
  }

  const ms = Date.parse(isoStr);

  if (Number.isNaN(ms)) {
    return isoStr;
  }

  const diffSec = Math.floor((ms - nowMs) / 1000);

  if (diffSec <= 0) {
    return 'due now';
  }

  if (diffSec < 60) {
    return 'in <1m';
  }

  const totalMins = Math.floor(diffSec / 60);

  if (totalMins < 60) {
    return `in ${totalMins}m`;
  }

  const totalHours = Math.floor(totalMins / 60);
  const remMins = totalMins % 60;

  if (totalHours < 24) {
    return remMins > 0 ? `in ${totalHours}h ${remMins}m` : `in ${totalHours}h`;
  }

  const days = Math.floor(totalHours / 24);
  const remHours = totalHours % 24;

  return remHours > 0 ? `in ${days}d ${remHours}h` : `in ${days}d`;
}

function localDayStartMs(ms: number) {
  const d = new Date(ms);

  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

function formatLocalTimeOnly(d: Date) {
  try {
    return d.toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' });
  } catch {
    return formatTime12(d.getHours(), d.getMinutes());
  }
}

function formatLocalDayPrefix(d: Date) {
  try {
    return d.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' });
  } catch {
    return `${DAY_NAMES_SHORT[d.getDay()]}, ${d.getMonth() + 1}/${d.getDate()}`;
  }
}

/**
 * Format an upcoming timestamp in local time plus a relative countdown.
 */
export function formatNextRun(isoStr: string | null | undefined, nowMs: number = Date.now()) {
  if (!isoStr) {
    return { primary: '—', countdown: '', overdue: false, exact: '' } satisfies NextRunFormat;
  }

  const ms = Date.parse(isoStr);

  if (Number.isNaN(ms)) {
    return {
      primary: isoStr,
      countdown: '',
      overdue: false,
      exact: isoStr,
    } satisfies NextRunFormat;
  }

  const d = new Date(ms);
  const dayDiff = Math.round((localDayStartMs(ms) - localDayStartMs(nowMs)) / 86_400_000);
  const timePart = formatLocalTimeOnly(d);

  const primary =
    dayDiff === 0
      ? `Today at ${timePart}`
      : dayDiff === 1
        ? `Tomorrow at ${timePart}`
        : `${formatLocalDayPrefix(d)} at ${timePart}`;

  let exact: string;

  try {
    exact = d.toLocaleString();
  } catch {
    exact = d.toISOString();
  }

  const diffSec = Math.floor((ms - nowMs) / 1000);

  return {
    primary,
    countdown: formatFutureRelTime(isoStr, nowMs),
    overdue: diffSec <= 0,
    exact,
  } satisfies NextRunFormat;
}

/**
 * Build a 5-field cron expression from UI preset options.
 */
export function buildCronFromPreset({
  frequency = 'daily',
  timeHHMM = '09:00',
  weekdays = [1],
  customCron = '',
}: CronPresetOptions = {}) {
  const freq = frequency.toLowerCase();

  if (freq === 'custom') {
    return customCron.trim();
  }

  const timeParts = timeHHMM.trim().split(':');
  let hr = Number.parseInt(timeParts[0], 10);
  let min = Number.parseInt(timeParts[1] || '0', 10);

  if (!Number.isInteger(hr) || hr < 0 || hr > 23) {
    hr = 9;
  }

  if (!Number.isInteger(min) || min < 0 || min > 59) {
    min = 0;
  }

  if (freq === 'weekdays') {
    return `${min} ${hr} * * 1-5`;
  }

  if (freq === 'weekly') {
    const cleanDays = Array.from(
      new Set(
        (isArrayOf(weekdays) ? weekdays : [])
          .map((d) => Number.parseInt(String(d), 10))
          .filter((d) => Number.isInteger(d) && d >= 0 && d <= 6)
      )
    ).sort((a, b) => a - b);

    const dow = cleanDays.length > 0 ? cleanDays.join(',') : '1';

    return `${min} ${hr} * * ${dow}`;
  }

  return `${min} ${hr} * * *`;
}

/**
 * Parse a 5-field cron expression back into UI preset state for timer editing.
 */
export function parseCronToPreset(cronExpr: string | null | undefined) {
  const raw = (cronExpr || '').trim();
  const parts = raw.split(/\s+/);

  if (parts.length !== 5) {
    return {
      frequency: 'custom',
      timeHHMM: '09:00',
      weekdays: [5],
      customCron: raw,
    } satisfies CronPresetState;
  }

  const [minStr, hrStr, domStr, monStr, dowStr] = parts;

  if (!(/^\d+$/.test(minStr) && /^\d+$/.test(hrStr)) || domStr !== '*' || monStr !== '*') {
    return {
      frequency: 'custom',
      timeHHMM: '09:00',
      weekdays: [5],
      customCron: raw,
    } satisfies CronPresetState;
  }

  const h = Number.parseInt(hrStr, 10);
  const m = Number.parseInt(minStr, 10);

  if (h < 0 || h > 23 || m < 0 || m > 59) {
    return {
      frequency: 'custom',
      timeHHMM: '09:00',
      weekdays: [5],
      customCron: raw,
    } satisfies CronPresetState;
  }

  const timeHHMM = `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;

  if (dowStr === '*') {
    return {
      frequency: 'daily',
      timeHHMM,
      weekdays: [5],
      customCron: raw,
    } satisfies CronPresetState;
  }

  if (dowStr === '1-5') {
    return {
      frequency: 'weekdays',
      timeHHMM,
      weekdays: [1, 2, 3, 4, 5],
      customCron: raw,
    } satisfies CronPresetState;
  }

  const days = parseCronDOWList(dowStr);

  if (days && days.length > 0) {
    return {
      frequency: 'weekly',
      timeHHMM,
      weekdays: days,
      customCron: raw,
    } satisfies CronPresetState;
  }

  return {
    frequency: 'custom',
    timeHHMM: '09:00',
    weekdays: [5],
    customCron: raw,
  } satisfies CronPresetState;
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
