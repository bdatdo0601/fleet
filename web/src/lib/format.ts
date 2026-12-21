import type { PathCatalogEntry, PathsCatalog, RepoSuggestion } from './types';

export function relTime(iso?: string | null, nowMs: number = Date.now()) {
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

  const units: [string, number][] = [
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

export function shortDate(iso?: string | null) {
  if (!iso) {
    return '-';
  }

  return iso.slice(0, 10);
}

export function daysUntil(iso?: string | null) {
  if (!iso) {
    return null;
  }

  const ms = Date.parse(iso);

  if (Number.isNaN(ms)) {
    return null;
  }

  return Math.floor((ms - Date.now()) / 86_400_000);
}

export function formatBytes(bytes: number | string | null | undefined) {
  const n = Number(bytes) || 0;

  if (n < 1024) {
    return `${n} B`;
  }

  if (n < 1024 * 1024) {
    return `${(n / 1024).toFixed(1)} KB`;
  }

  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function isClipboardWriter(clipboard: Clipboard | undefined): clipboard is Clipboard {
  return clipboard !== undefined && typeof clipboard.writeText === 'function';
}

export async function copyToClipboard(text: string) {
  const val = text;
  let copied = false;

  if (
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    isClipboardWriter(navigator.clipboard)
  ) {
    try {
      await navigator.clipboard.writeText(val);
      copied = true;
    } catch {
      copied = false;
    }
  }

  if (!copied && typeof document !== 'undefined') {
    const ta = document.createElement('textarea');
    ta.value = val;
    ta.className = 'offscreen-copy';
    ta.setAttribute('readonly', '');
    document.body.appendChild(ta);
    ta.focus();
    ta.select();

    try {
      // oxlint-disable-next-line typescript/no-deprecated -- non-HTTPS Tailscale clipboard fallback
      copied = document.execCommand('copy');
    } catch {
      copied = false;
    }

    ta.remove();
  }

  return copied;
}

export interface MessageTargetSpec {
  to_session?: string;
  to_device?: string;
  to_repo?: string;
}

export function formatMessageTarget(m?: MessageTargetSpec | null) {
  if (!m) {
    return 'all';
  }

  if (m.to_session) {
    return m.to_session;
  }

  if (m.to_device) {
    return `device:${m.to_device}`;
  }

  if (m.to_repo) {
    return `repo:${m.to_repo}`;
  }

  return 'all';
}

export function formatDefaultPoolHint(defaultDevices: string[] = []) {
  return `default (${defaultDevices.length > 0 ? defaultDevices.join(', ') : 'none'})`;
}

interface RepoBucket {
  value: string;
  repo: string;
  subpath: string;
  path: string;
  devices: Set<string>;
  matchesTarget: boolean;
  last_seen: string;
  use_count: number;
  sampleDetail: string;
}

function resolveSuggestionValue(
  entry: PathCatalogEntry,
  targets: string[],
  allHaveWS: boolean,
  deviceConfigs: { [device: string]: { workspace_dir?: string } }
) {
  const hasTargets = targets.length > 0;
  const matchesTarget = !hasTargets || targets.includes(entry.device);

  if (!(matchesTarget || (allHaveWS && entry.subpath))) {
    return null;
  }

  const devHasWS = Boolean(deviceConfigs[entry.device]?.workspace_dir);

  const value = hasTargets
    ? allHaveWS && entry.subpath
      ? entry.subpath
      : entry.tilde_path || entry.path
    : (devHasWS && entry.subpath) || entry.tilde_path || entry.path;

  return value ? { value, matchesTarget } : null;
}

function accumulateRepoBucket(
  byValue: Map<string, RepoBucket>,
  p: PathCatalogEntry,
  val: string,
  matchesTarget: boolean
) {
  const existing = byValue.get(val);

  if (!existing) {
    byValue.set(val, {
      value: val,
      repo: p.repo || '',
      subpath: p.subpath || '',
      path: p.path,
      devices: new Set([p.device]),
      matchesTarget,
      last_seen: p.last_seen || '',
      use_count: p.use_count || 1,
      sampleDetail: `${p.device}: ${p.path}`,
    });

    return;
  }

  existing.devices.add(p.device);
  existing.matchesTarget = existing.matchesTarget || matchesTarget;
  existing.use_count += p.use_count || 1;

  if ((p.last_seen || '') > existing.last_seen) {
    existing.last_seen = p.last_seen || '';
  }

  if (!existing.repo && p.repo) {
    existing.repo = p.repo;
  }
}

export function buildRepoSuggestions(
  catalog: Partial<PathsCatalog> | null | undefined,
  targetDevices: string[] = [],
  deviceConfigs: { [device: string]: { workspace_dir?: string } } = {}
) {
  const entries = (catalog && Array.isArray(catalog.paths) ? catalog.paths : []).filter(
    (p): p is PathCatalogEntry => Boolean(p.path)
  );

  const targets = Array.isArray(targetDevices) ? targetDevices.filter(Boolean) : [];

  const allHaveWS =
    targets.length > 0 && targets.every((d) => Boolean(deviceConfigs[d]?.workspace_dir));

  const byValue = new Map<string, RepoBucket>();

  for (const p of entries) {
    const resolved = resolveSuggestionValue(p, targets, allHaveWS, deviceConfigs);

    if (resolved) {
      accumulateRepoBucket(byValue, p, resolved.value, resolved.matchesTarget);
    }
  }

  return Array.from(byValue.values())
    .sort((a, b) => {
      if (a.matchesTarget !== b.matchesTarget) {
        return a.matchesTarget ? -1 : 1;
      }

      if (a.last_seen !== b.last_seen) {
        return a.last_seen > b.last_seen ? -1 : 1;
      }

      if (a.use_count !== b.use_count) {
        return b.use_count - a.use_count;
      }

      return a.value.localeCompare(b.value);
    })
    .map((item) => {
      const devList = Array.from(item.devices).sort();
      const repoTag = item.repo && item.repo !== item.value ? ` (${item.repo})` : '';
      const devTag = devList.length > 0 ? ` · ${devList.join(', ')}` : '';

      return {
        ...item,
        devices: devList,
        label: `${item.value}${repoTag}`,
        detail: `${item.repo ? `repo:${item.repo} · ` : ''}${item.sampleDetail}${devTag}`,
      } satisfies RepoSuggestion;
    });
}
