/**
 * Format a duration in whole seconds into a compact string ("45s", "12m", "2h15m", "3d4h").
 */
export function formatDuration(secs: number | string | null | undefined) {
  const s = Math.max(Math.floor(Number(secs) || 0), 0);

  if (s < 60) {
    return `${s}s`;
  }

  const mins = Math.floor(s / 60);

  if (mins < 60) {
    return `${mins}m`;
  }

  const hrs = Math.floor(mins / 60);
  const rem = mins % 60;

  if (hrs < 24) {
    return rem > 0 ? `${hrs}h${rem}m` : `${hrs}h`;
  }

  const days = Math.floor(hrs / 24);
  const remH = hrs % 24;

  return remH > 0 ? `${days}d${remH}h` : `${days}d`;
}

/**
 * Format a past ISO timestamp as a relative age string ("just now", "5m ago", "2h ago", "3d ago").
 */
export function relTime(iso: string | null | undefined, nowMs: number = Date.now()) {
  if (!iso) {
    return 'never';
  }

  const ms = Date.parse(iso);

  if (Number.isNaN(ms)) {
    return iso;
  }

  const secs = Math.max(Math.floor((nowMs - ms) / 1000), 0);

  if (secs < 45) {
    return 'just now';
  }

  const units: ReadonlyArray<readonly [string, number]> = [
    ['d', 86_400],
    ['h', 3600],
    ['m', 60],
  ];

  for (const [label, size] of units) {
    if (secs >= size) {
      return `${Math.floor(secs / size)}${label} ago`;
    }
  }

  return `${secs}s ago`;
}

/**
 * Format elapsed whole seconds/minutes since an ISO timestamp ("", "4s", "1m 5s").
 */
export function formatElapsedSince(isoStr: string | null | undefined, nowMs: number = Date.now()) {
  if (!isoStr) {
    return '';
  }

  const ts = Date.parse(isoStr);

  if (!Number.isFinite(ts)) {
    return '';
  }

  const diffSec = Math.floor((nowMs - ts) / 1000);

  if (diffSec < 1) {
    return '';
  }

  if (diffSec < 60) {
    return `${diffSec}s`;
  }

  const mins = Math.floor(diffSec / 60);
  const secs = diffSec % 60;

  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}
