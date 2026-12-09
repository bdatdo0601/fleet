import { tokenizeInlineMarkdown } from './markdownInline';
import { expandTabs, type InlineToken, leadingIndent, stripIndent } from './markdownSanitize';

export type TableAlignment = 'left' | 'center' | 'right' | null;

export interface HeadingBlock {
  type: 'heading';
  level: number;
  children: InlineToken[];
}

export interface ParagraphBlock {
  type: 'paragraph';
  children: InlineToken[];
}

export interface HrBlock {
  type: 'hr';
}

export interface BlockquoteBlock {
  type: 'blockquote';
  children: MarkdownBlock[];
}

export interface CodeBlock {
  type: 'code';
  lang: string;
  code: string;
}

export interface ListItem {
  checked: boolean | null;
  inline: InlineToken[];
  blocks: MarkdownBlock[];
}

export interface ListBlock {
  type: 'list';
  ordered: boolean;
  start: number;
  items: ListItem[];
}

export interface TableBlock {
  type: 'table';
  alignments: TableAlignment[];
  header: InlineToken[][];
  rows: InlineToken[][][];
}

export type MarkdownBlock =
  | HeadingBlock
  | ParagraphBlock
  | HrBlock
  | BlockquoteBlock
  | CodeBlock
  | ListBlock
  | TableBlock;

export interface FenceOpen {
  char: string;
  len: number;
  lang: string;
}

interface ListItemMatch {
  ordered: boolean;
  marker: string;
  start: number;
  indent: number;
  contentIndent: number;
  text: string;
}

export const FENCE_RE = /^ {0,3}(`{3,}|~{3,})([^\n]*)$/;
export const HEADING_RE = /^ {0,3}(#{1,6})(?:[ \t]+(.*)|[ \t]*)$/;
export const HR_RE = /^ {0,3}(?:(\*[ \t]*){3,}|(-[ \t]*){3,}|(_[ \t]*){3,})$/;
export const BLOCKQUOTE_RE = /^ {0,3}> ?(.*)$/;
const UL_RE = /^( *)([-*+])(?:[ \t]+(.*)|[ \t]*)$/;
const OL_RE = /^( *)(\d{1,9})([.)])(?:[ \t]+(.*)|[ \t]*)$/;
const TASK_RE = /^\[([ xX])\](?:[ \t]+(.*)|[ \t]*)$/;

export function matchFenceOpen(line: string) {
  const m = FENCE_RE.exec(line);

  if (!m) {
    return null;
  }

  const fence = m[1];
  const info = m[2] || '';

  if (fence[0] === '`' && info.includes('`')) {
    return null;
  }

  const lang = info.trim().split(/\s+/)[0] || '';

  return { char: fence[0], len: fence.length, lang } satisfies FenceOpen;
}

function trimTableEdgePipes(line: string) {
  let s = line.trim();

  if (s.startsWith('|')) {
    s = s.slice(1);
  }

  if (s.endsWith('|') && !s.endsWith('\\|')) {
    s = s.slice(0, -1);
  }

  return s;
}

function readTableBacktickRun(s: string, i: number, inCode: number) {
  let run = 1;

  while (i + run < s.length && s[i + run] === '`') {
    run += 1;
  }

  const nextInCode = inCode === 0 ? run : inCode === run ? 0 : inCode;

  return { slice: s.slice(i, i + run), nextI: i + run - 1, nextInCode };
}

function splitTableRow(line: string) {
  const s = trimTableEdgePipes(line);
  const cells: string[] = [];
  let cur = '';
  let inCode = 0;

  for (let i = 0; i < s.length; i++) {
    const ch = s[i];

    if (ch === '\\' && i + 1 < s.length) {
      cur += s[i + 1] === '|' ? '|' : ch + s[i + 1];
      i += 1;
      continue;
    }

    if (ch === '`') {
      const tick = readTableBacktickRun(s, i, inCode);
      cur += tick.slice;
      inCode = tick.nextInCode;
      i = tick.nextI;
      continue;
    }

    if (ch === '|' && inCode === 0) {
      cells.push(cur.trim());
      cur = '';
      continue;
    }

    cur += ch;
  }

  cells.push(cur.trim());

  return cells;
}

function parseTableDelimiter(line: string) {
  if (!line.includes('|')) {
    return null;
  }

  const cells = splitTableRow(line);

  if (cells.length === 0) {
    return null;
  }

  const alignments: TableAlignment[] = [];

  for (const c of cells) {
    if (!/^:?-{1,}:?$/.test(c)) {
      return null;
    }

    const left = c.startsWith(':');
    const right = c.endsWith(':');

    if (left && right) {
      alignments.push('center');
    } else if (left) {
      alignments.push('left');
    } else if (right) {
      alignments.push('right');
    } else {
      alignments.push(null);
    }
  }

  return alignments;
}

export function matchListItem(line: string) {
  const expanded = expandTabs(line);
  const ul = UL_RE.exec(expanded);

  if (ul && !HR_RE.test(expanded)) {
    const indent = ul[1].length;
    const markerLen = ul[2].length + 1;

    return {
      ordered: false,
      marker: ul[2],
      start: 1,
      indent,
      contentIndent: indent + markerLen,
      text: ul[3] || '',
    } satisfies ListItemMatch;
  }

  const ol = OL_RE.exec(expanded);

  if (ol) {
    const indent = ol[1].length;
    const markerLen = ol[2].length + ol[3].length + 1;

    return {
      ordered: true,
      marker: ol[3],
      start: Number.parseInt(ol[2], 10) || 1,
      indent,
      contentIndent: indent + markerLen,
      text: ol[4] || '',
    } satisfies ListItemMatch;
  }

  return null;
}

export function isTableStart(lines: string[], idx: number) {
  if (idx + 1 >= lines.length) {
    return false;
  }

  const hdrLine = lines[idx];

  if (!hdrLine.includes('|')) {
    return false;
  }

  const alignments = parseTableDelimiter(lines[idx + 1]);

  if (!alignments) {
    return false;
  }

  const hdrCells = splitTableRow(hdrLine);

  return hdrCells.length === alignments.length;
}

export function isBlockStarter(lines: string[], idx: number) {
  const line = lines[idx];

  if (!line || line.trim() === '') {
    return true;
  }

  return (
    Boolean(matchFenceOpen(line)) ||
    HEADING_RE.test(line) ||
    HR_RE.test(line) ||
    BLOCKQUOTE_RE.test(line) ||
    Boolean(matchListItem(line)) ||
    isTableStart(lines, idx)
  );
}

function isSameListContinuation(
  item: ListItemMatch | null,
  ordered: boolean,
  marker: string,
  baseIndent: number
): item is ListItemMatch {
  return Boolean(
    item &&
      item.ordered === ordered &&
      item.marker === marker &&
      item.indent <= baseIndent + 3 &&
      item.indent >= baseIndent
  );
}

function findNextNonBlankLine(lines: string[], startIdx: number) {
  let look = startIdx;

  while (look < lines.length && lines[look].trim() === '') {
    look += 1;
  }

  return look;
}

function stepListItemLine(
  lines: string[],
  i: number,
  bodyLines: string[],
  baseIndent: number,
  ordered: boolean,
  marker: string,
  minContIndent: number
) {
  const rawLine = lines[i];

  if (rawLine.trim() === '') {
    const look = findNextNonBlankLine(lines, i + 1);

    const canKeepBlank =
      look < lines.length &&
      !isSameListContinuation(matchListItem(lines[look]), ordered, marker, baseIndent) &&
      leadingIndent(lines[look]) >= minContIndent;

    if (!canKeepBlank) {
      return { done: true, nextIdx: look };
    }

    bodyLines.push('');

    return { done: false, nextIdx: i + 1 };
  }

  const nextItem = matchListItem(rawLine);

  if (nextItem && nextItem.indent < minContIndent && nextItem.indent <= baseIndent + 1) {
    return { done: true, nextIdx: i };
  }

  if (nextItem || leadingIndent(rawLine) >= minContIndent) {
    bodyLines.push(stripIndent(expandTabs(rawLine), minContIndent));

    return { done: false, nextIdx: i + 1 };
  }

  if (isBlockStarter(lines, i) || bodyLines[bodyLines.length - 1] === '') {
    return { done: true, nextIdx: i };
  }

  bodyLines.push(rawLine.trimStart());

  return { done: false, nextIdx: i + 1 };
}

function collectListItemBody(
  lines: string[],
  startIdx: number,
  firstText: string,
  baseIndent: number,
  ordered: boolean,
  marker: string,
  minContIndent: number
) {
  const bodyLines: string[] = [firstText];
  let i = startIdx;

  while (i < lines.length) {
    const step = stepListItemLine(lines, i, bodyLines, baseIndent, ordered, marker, minContIndent);
    i = step.nextIdx;

    if (step.done) {
      break;
    }
  }

  return { bodyLines, nextIdx: i };
}

export function parseListBlock(
  lines: string[],
  startIdx: number,
  parseInnerBlocks: (raw: string) => MarkdownBlock[]
) {
  const first = matchListItem(lines[startIdx]);

  if (!first) {
    return {
      block: { type: 'list', ordered: false, start: 1, items: [] } satisfies ListBlock,
      nextIdx: startIdx + 1,
    };
  }

  const { indent: baseIndent, ordered, marker, start } = first;
  const items: ListItem[] = [];
  let i = startIdx;

  while (i < lines.length) {
    const cur = matchListItem(lines[i]);

    if (!isSameListContinuation(cur, ordered, marker, baseIndent)) {
      break;
    }

    let firstText = cur.text;
    let checked: boolean | null = null;
    const taskMatch = TASK_RE.exec(firstText);

    if (taskMatch) {
      checked = taskMatch[1].toLowerCase() === 'x';
      firstText = taskMatch[2] || '';
    }

    const minContIndent = Math.max(cur.contentIndent, baseIndent + 2);

    const collected = collectListItemBody(
      lines,
      i + 1,
      firstText,
      baseIndent,
      ordered,
      marker,
      minContIndent
    );

    i = collected.nextIdx;

    const innerBlocks = parseInnerBlocks(collected.bodyLines.join('\n'));
    const hasLeadingPara = innerBlocks.length > 0 && innerBlocks[0].type === 'paragraph';

    const inline =
      hasLeadingPara && innerBlocks[0].type === 'paragraph' ? innerBlocks[0].children : [];

    const blocks = hasLeadingPara ? innerBlocks.slice(1) : innerBlocks;
    items.push({ checked, inline, blocks });
  }

  return {
    block: { type: 'list', ordered, start, items } satisfies ListBlock,
    nextIdx: i,
  };
}

function isTableRowLine(line: string) {
  if (!line || line.trim() === '' || !line.includes('|')) {
    return false;
  }

  return !(
    matchFenceOpen(line) ||
    HEADING_RE.test(line) ||
    HR_RE.test(line) ||
    BLOCKQUOTE_RE.test(line) ||
    matchListItem(line)
  );
}

export function parseTableBlock(lines: string[], startIdx: number) {
  const alignments = parseTableDelimiter(lines[startIdx + 1]);

  if (!alignments) {
    return null;
  }

  const colCount = alignments.length;

  const normalizeCells = (rawCells: string[]) => {
    const out: InlineToken[][] = [];

    for (let c = 0; c < colCount; c++) {
      out.push(tokenizeInlineMarkdown(rawCells[c] || ''));
    }

    return out;
  };

  const header = normalizeCells(splitTableRow(lines[startIdx]));
  const rows: InlineToken[][][] = [];
  let i = startIdx + 2;

  while (i < lines.length && isTableRowLine(lines[i])) {
    rows.push(normalizeCells(splitTableRow(lines[i])));
    i += 1;
  }

  return {
    block: { type: 'table', alignments, header, rows } satisfies TableBlock,
    nextIdx: i,
  };
}
