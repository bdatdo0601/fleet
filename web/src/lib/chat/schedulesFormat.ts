import {
  type CronPresetOptions,
  type CronPresetState,
  DAY_NAMES_PLURAL,
  DAY_NAMES_SHORT,
  type NextRunFormat,
} from './schedulesTypes';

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
