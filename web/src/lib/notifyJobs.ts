import { formatDuration } from './api';
import type { NotifyJob } from './types';

export function formatNotifyJobMode(job?: Partial<NotifyJob> | null) {
  const j = job || {};
  const mode = (j.mode || 'event').toLowerCase();
  const sec = j.interval_seconds || 0;
  const cad = sec > 0 ? `Every ${formatDuration(sec)}` : 'Scheduled';

  switch (mode) {
    case 'schedule':
      return j.always_notify ? `${cad} (summary)` : cad;
    case 'hybrid':
      return `Events + ${cad}`;
    default:
      return 'Events';
  }
}

export function formatNotifyJobLifetime(job?: Partial<NotifyJob> | null, nowMs = Date.now()) {
  const j = job || {};

  if (j.status && j.status !== 'active') {
    return j.status === 'completed' ? 'Completed' : 'Expired';
  }

  if (j.indefinite) {
    return 'Indefinite';
  }

  if (j.expires_at) {
    const expMs = Date.parse(j.expires_at);

    if (!Number.isNaN(expMs)) {
      const remSec = Math.floor((expMs - nowMs) / 1000);

      if (remSec <= 0) {
        return 'Expired';
      }

      return `Expires in ${formatDuration(remSec)}`;
    }
  }

  if (j.auto_expire !== false) {
    return 'Auto-retires when done';
  }

  return 'Active';
}

export function partitionNotifyJobs(jobs?: NotifyJob[] | null) {
  const active: NotifyJob[] = [];
  const retired: NotifyJob[] = [];

  for (const j of Array.isArray(jobs) ? jobs : []) {
    if ((j.status || 'active').toLowerCase() === 'active') {
      active.push(j);
    } else {
      retired.push(j);
    }
  }

  return { active, retired };
}
