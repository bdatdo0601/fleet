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

function textKey(text: string) {
  return text.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '');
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

/** Facts that do not repeat the headline or each other. */
export function distinctBriefingFacts(facts: readonly string[] | undefined, line: string) {
  const seen = new Set([textKey(line)]);
  const out: string[] = [];

  for (const fact of facts ?? []) {
    const key = textKey(fact);

    if (key && !seen.has(key)) {
      seen.add(key);
      out.push(fact);
    }
  }

  return out;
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

  if (briefingSummaryAddsDetail(item.summary, line)) {
    parts.push('', item.summary.trim());
  }

  const facts = distinctBriefingFacts(item.facts, line);

  if (facts.length > 0) {
    parts.push('', ...facts.map((f) => `- ${f}`));
  }

  if (item.open_loops && item.open_loops.length > 0) {
    parts.push(
      '',
      'Open loops:',
      ...item.open_loops.map(
        (l) => `- [${l.owner || 'unclear'}] ${l.ask}${l.by ? ` (${l.by})` : ''}`
      )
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
