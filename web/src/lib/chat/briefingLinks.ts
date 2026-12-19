import {
  type ExternalLink,
  providerShortLabel,
  type ResolvedExternalLink,
  resolveExternalLink,
} from '../externalLinks';

export interface BriefingLinkEntry {
  /** Original link, kept so actions (such as dropping a link) can send the stored URL back. */
  link: ExternalLink;
  resolved: ResolvedExternalLink;
  /** Full, untruncated label (falls back to the URL path when the label is missing or generic). */
  fullLabel: string;
}

export interface BriefingLinkGroup {
  key: string;
  label: string;
  entries: BriefingLinkEntry[];
}

const HOST_GROUPED_PROVIDERS = new Set(['', 'web', 'rss', 'related']);

function hostOf(rawUrl: string) {
  try {
    return new URL(rawUrl).hostname.replace(/^www\./i, '').toLowerCase();
  } catch {
    return '';
  }
}

function pathHint(rawUrl: string) {
  try {
    const parsed = new URL(rawUrl);
    const path = decodeURIComponent(parsed.pathname).replace(/\/+$/, '');

    return path && path !== '/' ? `${parsed.hostname.replace(/^www\./i, '')}${path}` : '';
  } catch {
    return '';
  }
}

function isGenericLabel(label: string, provider: string) {
  const lower = label.trim().toLowerCase();

  return !lower || lower === 'open' || lower === 'link' || lower === provider || lower === 'web';
}

export function briefingLinkGroupFor(link: Pick<ExternalLink, 'provider' | 'url'>) {
  const provider = (link.provider || '').trim().toLowerCase();

  if (!HOST_GROUPED_PROVIDERS.has(provider)) {
    return { key: `provider:${provider}`, label: providerShortLabel(provider) };
  }

  const host = hostOf(link.url || '');

  if (host) {
    return { key: `host:${host}`, label: host };
  }

  return { key: 'other', label: 'Other links' };
}

/**
 * Group Briefing links by provider (GitHub, Slack, ...) or, for generic web/RSS links, by site.
 * Deduplicates by resolved URL and keeps first-seen order for both groups and links.
 */
export function groupBriefingLinks(
  links: readonly ExternalLink[] | undefined,
  opts: { preferApp?: boolean } = {}
) {
  const groups = new Map<string, BriefingLinkGroup>();
  const seen = new Set<string>();

  for (const link of links ?? []) {
    const resolved = resolveExternalLink(link, { preferApp: opts.preferApp });

    if (!resolved) {
      continue;
    }

    const dedupKey = resolved.webHref || resolved.appHref;

    if (seen.has(dedupKey)) {
      continue;
    }

    seen.add(dedupKey);

    const rawLabel = (link.label || '').trim();

    const fullLabel = isGenericLabel(rawLabel, resolved.provider)
      ? pathHint(resolved.webHref) || rawLabel || resolved.label
      : rawLabel;

    const { key, label } = briefingLinkGroupFor(link);
    let group = groups.get(key);

    if (!group) {
      group = { key, label, entries: [] };
      groups.set(key, group);
    }

    group.entries.push({ link, resolved, fullLabel });
  }

  return [...groups.values()];
}

export function countBriefingLinks(groups: readonly BriefingLinkGroup[]) {
  return groups.reduce((sum, g) => sum + g.entries.length, 0);
}
