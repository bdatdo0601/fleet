export const DAY_NAMES_PLURAL = [
  'Sundays',
  'Mondays',
  'Tuesdays',
  'Wednesdays',
  'Thursdays',
  'Fridays',
  'Saturdays',
] as const;

export const DAY_NAMES_SHORT = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'] as const;

export type CronPresetFrequency = 'daily' | 'weekdays' | 'weekly' | 'custom';

function defaultLocalTZAbbr() {
  try {
    return (
      new Intl.DateTimeFormat(undefined, { timeZoneName: 'short' })
        .formatToParts(new Date())
        .find((p) => p.type === 'timeZoneName')?.value || ''
    );
  } catch {
    return '';
  }
}

const formatTime12 = (h: number, m: number) =>
  `${h % 12 || 12}:${String(m).padStart(2, '0')} ${h >= 12 ? 'PM' : 'AM'}`;

function parseDOWToken(token: string, set: Set<number>) {
  const m = /^(\d+)(?:-(\d+))?$/.exec(token.trim());

  if (!m) {
    return false;
  }

  const lo = Number.parseInt(m[1], 10);
  const hi = m[2] ? Number.parseInt(m[2], 10) : lo;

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
    if (!parseDOWToken(part, set)) {
      return null;
    }
  }

  return Array.from(set).sort((a, b) => a - b);
}

function describeDOW(dowStr: string, timeStr: string) {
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

  return days.length === 1
    ? `${DAY_NAMES_PLURAL[days[0]]} at ${timeStr}`
    : `${days.map((d) => DAY_NAMES_SHORT[d]).join(', ')} at ${timeStr}`;
}

function describeFixedCron(minStr: string, hrStr: string, domStr: string, dowStr: string) {
  const m = Number.parseInt(minStr, 10);
  const h = Number.parseInt(hrStr, 10);

  if (m < 0 || m > 59 || h < 0 || h > 23) {
    return '';
  }

  const timeStr = formatTime12(h, m);

  if (domStr === '*') {
    return describeDOW(dowStr, timeStr);
  }

  if (/^\d+$/.test(domStr) && dowStr === '*') {
    const dom = Number.parseInt(domStr, 10);

    return dom >= 1 && dom <= 31 ? `Monthly on day ${dom} at ${timeStr}` : '';
  }

  return '';
}

function parseStep(field: string) {
  const m = /^\*\/(\d+)$/.exec(field);

  return m ? Number.parseInt(m[1], 10) : 0;
}

function describeWildcardDateCron(minStr: string, hrStr: string) {
  if (hrStr === '*') {
    const step = parseStep(minStr);

    if (step > 0) {
      return `Every ${step}m`;
    }

    if (/^\d+$/.test(minStr)) {
      const m = Number.parseInt(minStr, 10);

      return m >= 0 && m <= 59 ? `Hourly at :${String(m).padStart(2, '0')}` : '';
    }

    return '';
  }

  if (minStr === '0') {
    const step = parseStep(hrStr);

    return step > 0 ? `Every ${step}h` : '';
  }

  return '';
}

export function describeCronExpr(
  cronExpr: string | null | undefined,
  tzAbbr = '',
  localTzAbbr = defaultLocalTZAbbr()
) {
  const raw = (cronExpr || '').trim();

  if (!raw) {
    return 'Cron';
  }

  const parts = raw.split(/\s+/);

  if (parts.length !== 5) {
    return `Cron: ${raw}`;
  }

  const [minStr, hrStr, domStr, monStr, dowStr] = parts;

  const base =
    domStr === '*' && monStr === '*' && dowStr === '*' && (hrStr === '*' || minStr === '0')
      ? describeWildcardDateCron(minStr, hrStr)
      : /^\d+$/.test(minStr) && /^\d+$/.test(hrStr) && monStr === '*'
        ? describeFixedCron(minStr, hrStr, domStr, dowStr)
        : '';

  if (!base) {
    return `Cron: ${raw}`;
  }

  const tz = tzAbbr.trim();
  const localTz = localTzAbbr.trim();

  const showTz =
    tz && (!localTz || tz !== localTz) && !base.startsWith('Every ') && !base.startsWith('Hourly');

  return showTz ? `${base} (${tz})` : base;
}

export function formatFutureRelTime(isoStr: string | null | undefined, nowMs = Date.now()) {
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

  const mins = Math.floor(diffSec / 60);

  if (mins < 60) {
    return `in ${mins}m`;
  }

  const hrs = Math.floor(mins / 60);

  if (hrs < 24) {
    return mins % 60 > 0 ? `in ${hrs}h ${mins % 60}m` : `in ${hrs}h`;
  }

  const days = Math.floor(hrs / 24);

  return hrs % 24 > 0 ? `in ${days}d ${hrs % 24}h` : `in ${days}d`;
}

export function formatNextRun(isoStr: string | null | undefined, nowMs = Date.now()) {
  if (!isoStr) {
    return { primary: '—', countdown: '', overdue: false, exact: '' };
  }

  const ms = Date.parse(isoStr);

  if (Number.isNaN(ms)) {
    return { primary: isoStr, countdown: '', overdue: false, exact: isoStr };
  }

  const d = new Date(ms);

  const dayStart = (t: number) => {
    const x = new Date(t);

    return new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  };

  const dayDiff = Math.round((dayStart(ms) - dayStart(nowMs)) / 86_400_000);
  let timePart: string;
  let dayPrefix: string;
  let exact: string;

  try {
    timePart = d.toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' });
    dayPrefix = d.toLocaleDateString(undefined, {
      weekday: 'short',
      month: 'short',
      day: 'numeric',
    });
    exact = d.toLocaleString();
  } catch {
    timePart = formatTime12(d.getHours(), d.getMinutes());
    dayPrefix = `${DAY_NAMES_SHORT[d.getDay()]}, ${d.getMonth() + 1}/${d.getDate()}`;
    exact = d.toISOString();
  }

  const primary =
    dayDiff === 0
      ? `Today at ${timePart}`
      : dayDiff === 1
        ? `Tomorrow at ${timePart}`
        : `${dayPrefix} at ${timePart}`;

  return {
    primary,
    countdown: formatFutureRelTime(isoStr, nowMs),
    overdue: Math.floor((ms - nowMs) / 1000) <= 0,
    exact,
  };
}

export function buildCronFromPreset(
  opts: {
    frequency?: string;
    timeHHMM?: string;
    weekdays?: readonly (number | string)[];
    customCron?: string;
  } = {}
) {
  const freq = (opts.frequency || 'daily').toLowerCase();

  if (freq === 'custom') {
    return (opts.customCron || '').trim();
  }

  const [hStr, mStr] = (opts.timeHHMM || '09:00').trim().split(':');
  const rawHr = Number.parseInt(hStr, 10);
  const rawMin = Number.parseInt(mStr || '0', 10);
  const hr = Number.isInteger(rawHr) && rawHr >= 0 && rawHr <= 23 ? rawHr : 9;
  const min = Number.isInteger(rawMin) && rawMin >= 0 && rawMin <= 59 ? rawMin : 0;

  if (freq === 'weekdays') {
    return `${min} ${hr} * * 1-5`;
  }

  if (freq === 'weekly') {
    const days = Array.from(
      new Set(
        (opts.weekdays || [1])
          .map((d) => Number.parseInt(String(d), 10))
          .filter((d) => Number.isInteger(d) && d >= 0 && d <= 6)
      )
    ).sort((a, b) => a - b);

    return `${min} ${hr} * * ${days.length > 0 ? days.join(',') : '1'}`;
  }

  return `${min} ${hr} * * *`;
}

export function parseCronToPreset(cronExpr: string | null | undefined) {
  const raw = (cronExpr || '').trim();

  const makeState = (frequency: CronPresetFrequency, timeHHMM: string, weekdays: number[]) => ({
    frequency,
    timeHHMM,
    weekdays,
    customCron: raw,
  });

  const fallback = makeState('custom', '09:00', [5]);
  const parts = raw.split(/\s+/);

  if (parts.length !== 5) {
    return fallback;
  }

  const [minStr, hrStr, domStr, monStr, dowStr] = parts;

  if (!(/^\d+$/.test(minStr) && /^\d+$/.test(hrStr)) || domStr !== '*' || monStr !== '*') {
    return fallback;
  }

  const h = Number.parseInt(hrStr, 10);
  const m = Number.parseInt(minStr, 10);

  if (h < 0 || h > 23 || m < 0 || m > 59) {
    return fallback;
  }

  const timeHHMM = `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;

  if (dowStr === '*') {
    return makeState('daily', timeHHMM, [5]);
  }

  if (dowStr === '1-5') {
    return makeState('weekdays', timeHHMM, [1, 2, 3, 4, 5]);
  }

  const days = parseCronDOWList(dowStr);

  return days && days.length > 0 ? makeState('weekly', timeHHMM, days) : fallback;
}
