import type { PacketOpenLoop } from '../triageTypes';
import type { BriefingItem } from './briefingGroups';

const MAX_FALLBACK_LINE = 120;

function isGenericSlackTitle(text: string) {
  return /^(Slack (message|mention|DM) in |Unmapped Slack reaction )/i.test(text.trim());
}

function collapseSpace(text: string) {
  return text.replace(/\s+/g, ' ').trim();
}

/** Cut text to at most `max` chars on a word boundary, adding an ellipsis when it was cut. */
export function truncateAtWord(text: string, max: number) {
  const clean = collapseSpace(text);

  if (clean.length <= max) {
    return clean;
  }

  const head = clean.slice(0, max - 1);
  const lastSpace = head.lastIndexOf(' ');
  const cut = lastSpace >= max / 2 ? head.slice(0, lastSpace) : head;

  return `${cut.replace(/[\s,;:\-–—]+$/, '')}…`;
}

function cleanFirstSentence(text: string) {
  const normalized = collapseSpace(text);

  if (!normalized) {
    return '';
  }

  const match = normalized.match(/^(.{12,120}?[.!?])(?:\s|$)/);

  return match ? match[1].trim() : truncateAtWord(normalized, MAX_FALLBACK_LINE);
}

export function briefLineForItem(
  item: Pick<BriefingItem, 'brief_line' | 'title' | 'summary' | 'group_label'>
) {
  const rawBrief = item.brief_line.trim();
  const title = item.title.trim();
  const summary = collapseSpace(item.summary);
  const isInboxTitle = /^inbox item needs review:/i.test(title);
  const effectiveRaw = rawBrief || title;

  if (rawBrief && !isGenericSlackTitle(rawBrief) && !/^inbox item needs review:/i.test(rawBrief)) {
    return rawBrief;
  }

  if (isInboxTitle) {
    const fileName = title.replace(/^inbox item needs review:\s*/i, '').trim();
    const hint = summary.replace(/^Reason:\s*/i, '').trim();

    return hint ? `${fileName} — ${hint}` : fileName;
  }

  if (isGenericSlackTitle(effectiveRaw) && summary) {
    return cleanFirstSentence(summary);
  }

  if (item.group_label.toLowerCase().startsWith('slack') && /^slack:\s*/i.test(effectiveRaw)) {
    const stripped = effectiveRaw.replace(/^slack:\s*/i, '').trim();

    if (stripped) {
      return stripped;
    }
  }

  return effectiveRaw || cleanFirstSentence(summary) || title;
}

const STOPWORDS = new Set([
  'the',
  'and',
  'for',
  'with',
  'from',
  'that',
  'this',
  'into',
  'still',
  'not',
  'yet',
  'are',
  'was',
  'were',
  'has',
  'have',
  'had',
  'been',
  'all',
  'can',
  'will',
  'our',
  'your',
  'its',
  'per',
  'via',
]);

function textKey(text: string) {
  return text.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '');
}

/** Lowercase letter/digit tokens of length >= 2 excluding common stopwords. */
export function contentTokens(text: string) {
  const out = new Set<string>();
  const matches = text.toLowerCase().match(/[\p{L}\p{N}]{2,}/gu);

  if (!matches) {
    return out;
  }

  for (const tok of matches) {
    if (!STOPWORDS.has(tok)) {
      out.add(tok);
    }
  }

  return out;
}

/** True when `candidate` substantially repeats `reference`. */
export function textOverlaps(candidate: string, reference: string, threshold: number) {
  const ck = textKey(candidate);

  if (!ck) {
    return false;
  }

  if (ck === textKey(reference)) {
    return true;
  }

  const cTokens = contentTokens(candidate);

  if (cTokens.size < 3) {
    return false;
  }

  const rTokens = contentTokens(reference);

  if (rTokens.size === 0) {
    return false;
  }

  let shared = 0;

  for (const tok of cTokens) {
    if (rTokens.has(tok)) {
      shared += 1;
    }
  }

  return shared / cTokens.size >= threshold;
}

/** True when the summary says more than the one-line headline already shown. */
export function briefingSummaryAddsDetail(summary: string, line: string) {
  const sk = textKey(summary);

  if (!sk) {
    return false;
  }

  const lk = textKey(line);

  return !(lk && sk.startsWith(lk) && sk.length - lk.length < 12);
}

/** Facts that do not repeat the headline, summary, or each other. */
export function distinctBriefingFacts(
  facts: readonly string[] | undefined,
  line: string,
  summary = ''
) {
  const out: string[] = [];

  for (const fact of facts ?? []) {
    if (!textKey(fact)) {
      continue;
    }

    if (line && textOverlaps(fact, line, 0.7)) {
      continue;
    }

    if (summary && textOverlaps(fact, summary, 0.65)) {
      continue;
    }

    if (out.some((kept) => textOverlaps(fact, kept, 0.75))) {
      continue;
    }

    out.push(fact);
  }

  return out;
}

function normalizeOpenLoop(raw: PacketOpenLoop) {
  const ask = (raw.ask || '').trim();

  if (!ask) {
    return null;
  }

  const owner = (raw.owner || '').trim().toLowerCase() || 'unclear';
  const by = (raw.by || '').trim();

  return (by ? { ask, owner, by } : { ask, owner }) satisfies PacketOpenLoop;
}

function mergeOpenLoopInto(kept: PacketOpenLoop[], cand: PacketOpenLoop) {
  const match = kept.find(
    (k) => textOverlaps(cand.ask, k.ask, 0.65) || textOverlaps(k.ask, cand.ask, 0.65)
  );

  if (!match) {
    kept.push(cand);

    return;
  }

  if (cand.owner === 'user' && match.owner !== 'user') {
    match.owner = 'user';

    if (!match.by && cand.by) {
      match.by = cand.by;
    }
  }
}

/** Deduplicate open loops keeping the newest wording, prioritizing user-owned items, and optionally dropping restatements of `suggestedAction`. */
export function distinctOpenLoops(
  loops: readonly PacketOpenLoop[] | undefined,
  opts: { suggestedAction?: string; max?: number } = {}
) {
  if (!loops || loops.length === 0) {
    return [];
  }

  const suggested = (opts.suggestedAction || '').trim();
  const kept: PacketOpenLoop[] = [];

  for (let i = loops.length - 1; i >= 0; i -= 1) {
    const cand = normalizeOpenLoop(loops[i]);

    if (!cand) {
      continue;
    }

    if (cand.owner !== 'user' && suggested && textOverlaps(cand.ask, suggested, 0.75)) {
      continue;
    }

    mergeOpenLoopInto(kept, cand);
  }

  kept.reverse();

  const ordered = [
    ...kept.filter((l) => l.owner === 'user'),
    ...kept.filter((l) => l.owner !== 'user'),
  ];

  return opts.max && opts.max > 0 ? ordered.slice(0, opts.max) : ordered;
}

/** Plain-text rendering of a Briefing card for copying. */
export function formatBriefingPlainText(
  item: Pick<
    BriefingItem,
    | 'brief_line'
    | 'title'
    | 'summary'
    | 'group_label'
    | 'facts'
    | 'open_loops'
    | 'suggested_action'
    | 'external_links'
  >
) {
  const line = briefLineForItem(item);
  const parts = [line];

  const showSummary = briefingSummaryAddsDetail(item.summary, line);

  if (showSummary) {
    parts.push('', item.summary.trim());
  }

  const facts = distinctBriefingFacts(item.facts, line, showSummary ? item.summary : '');

  if (facts.length > 0) {
    parts.push('', ...facts.map((f) => `- ${f}`));
  }

  const loops = distinctOpenLoops(item.open_loops);

  if (loops.length > 0) {
    parts.push(
      '',
      'Open loops:',
      ...loops.map((l) => `- [${l.owner || 'unclear'}] ${l.ask}${l.by ? ` (${l.by})` : ''}`)
    );
  }

  if (item.suggested_action.trim()) {
    parts.push('', `Next: ${item.suggested_action.trim()}`);
  }

  const links = (item.external_links ?? []).filter((l) => l.url);

  if (links.length > 0) {
    parts.push('', 'Links:', ...links.map((l) => `- ${l.label ? `${l.label}: ` : ''}${l.url}`));
  }

  return parts.join('\n');
}
