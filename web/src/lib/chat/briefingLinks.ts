import {
  type ExternalLink,
  providerShortLabel,
  type ResolvedExternalLink,
  readPreferNativeAppLinks,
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
const GH_ACTIONS_RUN_RE = /^\/([^/]+\/[^/]+)\/actions\/runs\/(\d+)(?:\/job\/\d+)?\/?$/;
const GH_PR_RE = /^\/[^/]+\/[^/]+\/pull\/(\d+)(?:\/.*)?$/;
const GH_ISSUE_RE = /^\/[^/]+\/[^/]+\/issues\/(\d+)(?:\/.*)?$/;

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

  return (
    !lower ||
    lower === 'open' ||
    lower === 'link' ||
    lower === 'ci' ||
    lower === 'ci run' ||
    lower === 'github' ||
    lower === provider ||
    lower === 'web'
  );
}

interface CanonicalGitHubInfo {
  resolved: ResolvedExternalLink;
  fullLabel: string;
  runId?: string;
}

function canonicalizeGitHubLink(rawLabel: string, resolved: ResolvedExternalLink) {
  if (!resolved.webHref) {
    return null;
  }

  let parsed: URL;

  try {
    parsed = new URL(resolved.webHref);
  } catch {
    return null;
  }

  const host = parsed.hostname.toLowerCase();

  if (resolved.provider !== 'github' && host !== 'github.com') {
    return null;
  }

  if (!isGenericLabel(rawLabel, resolved.provider)) {
    return null;
  }

  const runMatch = parsed.pathname.match(GH_ACTIONS_RUN_RE);

  if (runMatch) {
    const [, ownerRepo, runId] = runMatch;
    const runUrl = `https://github.com/${ownerRepo}/actions/runs/${runId}`;

    const nextResolved: ResolvedExternalLink = {
      ...resolved,
      primaryHref: resolved.isNativeApp ? resolved.primaryHref : runUrl,
      webHref: runUrl,
      title: resolved.isNativeApp ? resolved.title : runUrl,
    };

    return { resolved: nextResolved, fullLabel: 'CI Run', runId } satisfies CanonicalGitHubInfo;
  }

  const prMatch = parsed.pathname.match(GH_PR_RE);

  if (prMatch) {
    return { resolved, fullLabel: `PR #${prMatch[1]}` } satisfies CanonicalGitHubInfo;
  }

  const issueMatch = parsed.pathname.match(GH_ISSUE_RE);

  if (issueMatch) {
    return { resolved, fullLabel: `Issue #${issueMatch[1]}` } satisfies CanonicalGitHubInfo;
  }

  return null;
}

function resolveBriefingLinkEntry(link: ExternalLink, preferApp: boolean | undefined) {
  const baseResolved = resolveExternalLink(link, { preferApp });

  if (!baseResolved) {
    return null;
  }

  const rawLabel = (link.label || '').trim();
  const ghCanon = canonicalizeGitHubLink(rawLabel, baseResolved);
  const resolved = ghCanon ? ghCanon.resolved : baseResolved;

  const fullLabel = ghCanon
    ? ghCanon.fullLabel
    : isGenericLabel(rawLabel, resolved.provider)
      ? pathHint(resolved.webHref) || rawLabel || resolved.label
      : rawLabel;

  return {
    dedupKey: resolved.webHref || resolved.appHref,
    entry: { link, resolved, fullLabel } satisfies BriefingLinkEntry,
    runId: ghCanon?.runId,
  };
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

function distinguishLabels(entries: BriefingLinkEntry[]) {
  const byLabel = new Map<string, BriefingLinkEntry[]>();

  for (const entry of entries) {
    const key = entry.fullLabel.toLowerCase().replace(/\s+/g, ' ');
    const matches = byLabel.get(key) ?? [];
    matches.push(entry);
    byLabel.set(key, matches);
  }

  for (const matches of byLabel.values()) {
    if (matches.length < 2) {
      continue;
    }

    const hints = matches.map(({ resolved }) => pathHint(resolved.webHref));

    const distinctPaths =
      hints.every((hint) => hint && hint.length <= 48) && new Set(hints).size === matches.length;

    for (const [index, entry] of matches.entries()) {
      const detail =
        entry.resolved.provider === 'slack'
          ? `Message ${index + 1}`
          : distinctPaths
            ? hints[index]
            : `#${index + 1}`;

      entry.fullLabel += ` · ${detail}`;
    }
  }
}

function getOrCreateLinkGroup(groups: Map<string, BriefingLinkGroup>, link: ExternalLink) {
  const { key, label } = briefingLinkGroupFor(link);
  let group = groups.get(key);

  if (!group) {
    group = { key, label, entries: [] };
    groups.set(key, group);
  }

  return group;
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
  const preferApp = opts.preferApp ?? readPreferNativeAppLinks();
  const runEntries: Array<{ entry: BriefingLinkEntry; runId: string }> = [];
  const runIds = new Set<string>();

  for (const link of links ?? []) {
    const item = resolveBriefingLinkEntry(link, preferApp);

    if (!item || seen.has(item.dedupKey)) {
      continue;
    }

    seen.add(item.dedupKey);
    getOrCreateLinkGroup(groups, link).entries.push(item.entry);

    if (item.runId) {
      runIds.add(item.runId);
      runEntries.push({ entry: item.entry, runId: item.runId });
    }
  }

  if (runIds.size > 1) {
    for (const item of runEntries) {
      item.entry.fullLabel = `CI run #${item.runId}`;
    }
  }

  for (const group of groups.values()) {
    distinguishLabels(group.entries);
  }

  return [...groups.values()];
}

export function countBriefingLinks(groups: readonly BriefingLinkGroup[]) {
  return groups.reduce((sum, g) => sum + g.entries.length, 0);
}
