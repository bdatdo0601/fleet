import { formatDuration } from '../format';
import {
  buildCronFromPreset,
  type CronPresetFrequency,
  DAY_NAMES_PLURAL,
  DAY_NAMES_SHORT,
  describeCronExpr,
  formatFutureRelTime,
  formatNextRun,
  parseCronToPreset,
} from './schedulesFormat';

export {
  buildCronFromPreset,
  type CronPresetFrequency,
  DAY_NAMES_PLURAL,
  DAY_NAMES_SHORT,
  describeCronExpr,
  formatFutureRelTime,
  formatNextRun,
  parseCronToPreset,
};

export type ScheduleKind = 'timer' | 'watch' | 'builtin';

export const SCHEDULE_FILTER_CHIPS: readonly {
  readonly id: 'all' | ScheduleKind;
  readonly label: string;
}[] = [
  { id: 'all', label: 'All' },
  { id: 'timer', label: 'Timers' },
  { id: 'watch', label: 'Watches' },
  { id: 'builtin', label: 'Built-in' },
];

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
  timezone?: string;
  settings_tab?: string;
  cadence: string;
  raw: RawTimerRecord | RawWatchRecord | RawBuiltinScheduleRecord;
  rawTimer?: RawTimerRecord;
}

const str = (val?: string, fallback = '') => val || fallback;
const num = (val?: number, fallback = 0) => val ?? fallback;

function timerCadence(t: RawTimerRecord, subkind: string, serverTZAbbr: string) {
  if (subkind === 'cron') {
    return describeCronExpr(t.cron_expr, serverTZAbbr);
  }

  if (subkind === 'once') {
    return 'One-shot';
  }

  return (t.interval_seconds ?? 0) > 0
    ? `Every ${formatDuration(t.interval_seconds)}`
    : 'Scheduled';
}

function normalizeTimer(t: RawTimerRecord, serverTZAbbr: string) {
  const subkind = str(t.schedule_kind, 'interval').toLowerCase();

  return {
    kind: 'timer',
    subkind,
    id: t.id,
    title: str(t.name, t.id),
    description: str(t.prompt),
    channel_id: str(t.channel_id, 'general'),
    topic_id: str(t.topic_id),
    topic_slug: str(t.topic_slug),
    topic_title: str(t.topic_title),
    enabled: Boolean(t.enabled),
    next_run_at: str(t.next_run_at),
    last_run_at: str(t.last_run_at),
    updated_at: str(t.updated_at, str(t.created_at)),
    run_count: num(t.run_count),
    max_runs: num(t.max_runs),
    expires_at: str(t.expires_at),
    model: str(t.model),
    cron_expr: str(t.cron_expr),
    interval_seconds: num(t.interval_seconds),
    fire_at: str(t.fire_at),
    cadence: timerCadence(t, subkind, serverTZAbbr),
    raw: t,
    rawTimer: t,
  } satisfies NormalizedScheduleItem;
}

function normalizeWatch(w: RawWatchRecord) {
  const evList = w.events && w.events.length > 0 ? w.events.join(', ') : 'waiting, idle, closed';
  const target = w.target_name || w.target_session || w.target_device || w.id;
  const ts = w.updated_at || w.created_at || '';

  return {
    kind: 'watch',
    subkind: w.once ? 'once' : 'watch',
    id: w.id,
    title: `Watch: ${target}`,
    description: `Events: ${evList}${w.target_session ? ` (session ${w.target_session})` : ''}`,
    channel_id: str(w.channel_id, 'general'),
    topic_id: str(w.topic_id),
    topic_slug: '',
    topic_title: '',
    enabled: true,
    status: 'active',
    next_run_at: '',
    last_run_at: ts,
    updated_at: ts,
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

function normalizeBuiltin(b: RawBuiltinScheduleRecord) {
  return {
    kind: 'builtin',
    subkind: str(b.kind, 'builtin').toLowerCase(),
    id: b.id,
    title: str(b.name, b.id),
    description: str(b.description),
    channel_id: str(b.channel_id, 'general'),
    topic_id: '',
    topic_slug: '',
    topic_title: '',
    enabled: b.enabled !== false,
    next_run_at: str(b.next_run_at),
    last_run_at: str(b.last_run_at),
    updated_at: '',
    run_count: 0,
    max_runs: 0,
    expires_at: '',
    model: '',
    cron_expr: '',
    interval_seconds: num(b.interval_seconds),
    timezone: str(b.timezone),
    settings_tab: str(b.settings_tab, 'general'),
    cadence: str(b.schedule_label, 'Built-in'),
    raw: b,
  } satisfies NormalizedScheduleItem;
}

export function normalizeScheduleItems(payload: SchedulesPayload | null | undefined) {
  const src = payload || {};
  const tz = (src.server_tz_abbr || '').trim();
  const active: NormalizedScheduleItem[] = [];
  const inactive: NormalizedScheduleItem[] = [];

  const pushAll = <T>(
    list: readonly (T | null | undefined)[] | undefined,
    fn: (raw: T) => NormalizedScheduleItem
  ) => {
    for (const raw of list ?? []) {
      if (raw) {
        const item = fn(raw);
        (item.enabled ? active : inactive).push(item);
      }
    }
  };

  pushAll(src.timers, (t) => normalizeTimer(t, tz));
  pushAll(src.watches, normalizeWatch);
  pushAll(src.builtin, normalizeBuiltin);

  active.sort((a, b) => {
    const aMs = a.next_run_at ? Date.parse(a.next_run_at) : Number.NaN;
    const bMs = b.next_run_at ? Date.parse(b.next_run_at) : Number.NaN;
    const aOk = Number.isFinite(aMs);
    const bOk = Number.isFinite(bMs);

    if (aOk && bOk && aMs !== bMs) {
      return aMs - bMs;
    }

    return aOk !== bOk ? (aOk ? -1 : 1) : a.title.localeCompare(b.title);
  });

  inactive.sort((a, b) => {
    const tA = a.updated_at || a.last_run_at || '';
    const tB = b.updated_at || b.last_run_at || '';

    return tA !== tB ? tB.localeCompare(tA) : a.title.localeCompare(b.title);
  });

  return { active, inactive };
}

export function filterScheduleItems(
  items: readonly NormalizedScheduleItem[] | null | undefined,
  opts: { kindFilter?: string; query?: string } = {}
) {
  const k = (opts.kindFilter || 'all').toLowerCase();
  const q = (opts.query || '').trim().toLowerCase();

  return (items ?? []).filter((item) => {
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
    ].some((v) => (v || '').toLowerCase().includes(q));
  });
}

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

export function toDatetimeLocalValue(isoStr: string | null | undefined) {
  const ms = isoStr ? Date.parse(isoStr) : Number.NaN;

  if (Number.isNaN(ms)) {
    return '';
  }

  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');

  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function kindBadgeLabel(item: Pick<NormalizedScheduleItem, 'kind' | 'subkind'>) {
  if (item.kind === 'timer') {
    return item.subkind === 'cron' ? 'Cron' : item.subkind === 'once' ? 'One-shot' : 'Interval';
  }

  if (item.kind === 'watch') {
    return item.subkind === 'once' ? 'Watch (1x)' : 'Watch';
  }

  return 'Built-in';
}

export const scheduleDotClass = (item: Pick<NormalizedScheduleItem, 'enabled'>) =>
  item.enabled ? 'topic-dot topic-dot-open' : 'topic-dot topic-dot-archived';
