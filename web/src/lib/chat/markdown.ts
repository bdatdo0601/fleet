const ESCAPABLE_CHARS = new Set(Array.from('!"#$%&\'()*+,-./:;<=>?@[\\]^_`{|}~'));

export interface TextToken {
  type: 'text';
  text: string;
}

export interface BrToken {
  type: 'br';
}

export interface CodeToken {
  type: 'code';
  text: string;
}

export interface StrongToken {
  type: 'strong';
  children: InlineToken[];
}

export interface EmToken {
  type: 'em';
  children: InlineToken[];
}

export interface DelToken {
  type: 'del';
  children: InlineToken[];
}

export interface LinkToken {
  type: 'link';
  href: string;
  title: string;
  children: InlineToken[];
}

export interface ImageToken {
  type: 'image';
  src: string;
  alt: string;
  title: string;
}

export type InlineToken =
  | TextToken
  | BrToken
  | CodeToken
  | StrongToken
  | EmToken
  | DelToken
  | LinkToken
  | ImageToken;

export interface TokenizeInlineOptions {
  depth?: number;
  insideLink?: boolean;
}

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

interface FenceOpen {
  char: string;
  len: number;
  lang: string;
}

interface LinkDestAndTitle {
  dest: string;
  title: string;
  endParenIdx: number;
}

interface ListItemMatch {
  ordered: boolean;
  marker: string;
  start: number;
  indent: number;
  contentIndent: number;
  text: string;
}

function hasControlOrWhitespace(s: string) {
  if (/\s/.test(s)) {
    return true;
  }

  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i);

    if (code <= 0x1f || code === 0x7f) {
      return true;
    }
  }

  return false;
}

function sanitizeSchemeHref(s: string, colonIdx: number) {
  const scheme = s.slice(0, colonIdx).toLowerCase();

  if (scheme === 'http' || scheme === 'https') {
    const rest = s.slice(colonIdx + 1);

    return rest.startsWith('//') && rest.length > 2 ? s : '';
  }

  if (scheme === 'mailto') {
    return s.length > 'mailto:'.length ? s : '';
  }

  return '';
}

/**
 * Sanitize a markdown link href, permitting http(s), mailto, same-origin relative paths, and #fragments.
 */
export function sanitizeLinkHref(rawUrl: string | null | undefined) {
  let s = (rawUrl ?? '').trim();

  if (!s) {
    return '';
  }

  if (s.startsWith('<') && s.endsWith('>')) {
    s = s.slice(1, -1).trim();
  }

  if (!s || hasControlOrWhitespace(s)) {
    return '';
  }

  if (s.startsWith('#')) {
    return s;
  }

  if (s.startsWith('/')) {
    return s.startsWith('//') || s.startsWith('/\\') ? '' : s;
  }

  const colonIdx = s.indexOf(':');

  return colonIdx > 0 ? sanitizeSchemeHref(s, colonIdx) : '';
}

function isWordChar(ch: string) {
  return Boolean(ch && /[a-zA-Z0-9_]/.test(ch));
}

function isWhitespace(ch: string) {
  return !ch || /\s/.test(ch);
}

function expandTabs(str: string) {
  return str.replace(/\t/g, '  ');
}

function leadingIndent(line: string) {
  let indent = 0;

  for (const ch of line) {
    if (ch === ' ') {
      indent += 1;
    } else if (ch === '\t') {
      indent += 2;
    } else {
      break;
    }
  }

  return indent;
}

function stripIndent(line: string, cols: number) {
  let removed = 0;
  let idx = 0;

  while (idx < line.length && removed < cols) {
    if (line[idx] === ' ') {
      removed += 1;
      idx += 1;
    } else if (line[idx] === '\t') {
      removed += 2;
      idx += 1;
    } else {
      break;
    }
  }

  return line.slice(idx);
}

function hasExtraClosingBracket(url: string, closeChar: string) {
  const openChar = closeChar === ')' ? '(' : closeChar === ']' ? '[' : '{';
  let openCount = 0;
  let closeCount = 0;

  for (const ch of url) {
    if (ch === openChar) {
      openCount += 1;
    } else if (ch === closeChar) {
      closeCount += 1;
    }
  }

  return closeCount > openCount;
}

function trimTrailingURLPunctuation(raw: string) {
  let url = raw;

  while (url.length > 0) {
    const last = url[url.length - 1];

    if ('.,;:!?\'"*_~'.includes(last)) {
      url = url.slice(0, -1);
      continue;
    }

    if ((last === ')' || last === ']' || last === '}') && hasExtraClosingBracket(url, last)) {
      url = url.slice(0, -1);
      continue;
    }

    break;
  }

  return url;
}

function findExactBackticks(text: string, start: number, count: number) {
  let pos = start;

  while (pos < text.length) {
    const idx = text.indexOf('`', pos);

    if (idx === -1) {
      return -1;
    }

    let end = idx;

    while (end < text.length && text[end] === '`') {
      end += 1;
    }

    if (end - idx === count) {
      return idx;
    }

    pos = end;
  }

  return -1;
}

function skipBacktickSpan(text: string, pos: number) {
  let run = 1;

  while (pos + run < text.length && text[pos + run] === '`') {
    run += 1;
  }

  const closeTicks = findExactBackticks(text, pos + run, run);

  return closeTicks !== -1 ? closeTicks + run : pos + run;
}

function findClosingBracket(text: string, openIdx: number) {
  let depth = 1;
  let pos = openIdx + 1;

  while (pos < text.length) {
    const ch = text[pos];

    if (ch === '\\' && pos + 1 < text.length) {
      pos += 2;
      continue;
    }

    if (ch === '`') {
      pos = skipBacktickSpan(text, pos);
      continue;
    }

    if (ch === '[') {
      depth += 1;
    } else if (ch === ']') {
      depth -= 1;

      if (depth === 0) {
        return pos;
      }
    }

    pos += 1;
  }

  return -1;
}

function skipLinkSpace(text: string, startPos: number) {
  let pos = startPos;

  while (pos < text.length && (text[pos] === ' ' || text[pos] === '\t' || text[pos] === '\n')) {
    pos += 1;
  }

  return pos;
}

function parseAngleBracketDest(text: string, startPos: number) {
  let pos = startPos + 1;
  const start = pos;

  while (pos < text.length && text[pos] !== '>' && text[pos] !== '\n') {
    pos += text[pos] === '\\' && pos + 1 < text.length ? 2 : 1;
  }

  if (pos >= text.length || text[pos] !== '>') {
    return null;
  }

  return { dest: text.slice(start, pos), nextPos: pos + 1 };
}

function parsePlainDest(text: string, startPos: number) {
  let pos = startPos;
  let parenDepth = 0;

  while (pos < text.length) {
    const ch = text[pos];

    if (ch === '\\' && pos + 1 < text.length) {
      pos += 2;
      continue;
    }

    if (ch === '(') {
      parenDepth += 1;
    } else if (ch === ')') {
      if (parenDepth === 0) {
        break;
      }

      parenDepth -= 1;
    } else if (/\s/.test(ch)) {
      break;
    }

    pos += 1;
  }

  const dest = text.slice(startPos, pos).replace(/\\([!"#$%&'()*+,-./:;<=>?@[\\\]^_`{|}~])/g, '$1');

  return { dest, nextPos: pos };
}

function parseLinkTitle(text: string, startPos: number) {
  let pos = startPos;

  if (pos >= text.length || (text[pos] !== '"' && text[pos] !== "'" && text[pos] !== '(')) {
    return { title: '', nextPos: pos };
  }

  const closeChar = text[pos] === '(' ? ')' : text[pos];
  pos += 1;
  const tStart = pos;

  while (pos < text.length && text[pos] !== closeChar) {
    pos += text[pos] === '\\' && pos + 1 < text.length ? 2 : 1;
  }

  if (pos >= text.length || text[pos] !== closeChar) {
    return null;
  }

  const title = text.slice(tStart, pos).replace(/\\([!"#$%&'()*+,-./:;<=>?@[\\\]^_`{|}~])/g, '$1');

  return { title, nextPos: skipLinkSpace(text, pos + 1) };
}

function parseLinkDestAndTitle(text: string, openParenIdx: number) {
  const afterOpen = skipLinkSpace(text, openParenIdx + 1);

  if (afterOpen >= text.length) {
    return null;
  }

  const destParsed =
    text[afterOpen] === '<'
      ? parseAngleBracketDest(text, afterOpen)
      : parsePlainDest(text, afterOpen);

  if (!destParsed) {
    return null;
  }

  const beforeTitle = skipLinkSpace(text, destParsed.nextPos);
  const titleParsed = parseLinkTitle(text, beforeTitle);

  if (!titleParsed) {
    return null;
  }

  const pos = titleParsed.nextPos;

  if (pos >= text.length || text[pos] !== ')') {
    return null;
  }

  return {
    dest: destParsed.dest,
    title: titleParsed.title,
    endParenIdx: pos,
  } satisfies LinkDestAndTitle;
}

function isValidClosingDelimiter(text: string, pos: number, start: number, delim: string) {
  if (!text.startsWith(delim, pos) || pos <= start) {
    return false;
  }

  const prev = pos > 0 ? text[pos - 1] : '';
  const next = pos + delim.length < text.length ? text[pos + delim.length] : '';
  const underscoreStyle = delim[0] === '_';

  return !(isWhitespace(prev) || (underscoreStyle && isWordChar(next)));
}

function findClosingDelimiter(text: string, start: number, delim: string) {
  let pos = start;

  while (pos < text.length) {
    const ch = text[pos];

    if (ch === '\\' && pos + 1 < text.length) {
      pos += 2;
      continue;
    }

    if (ch === '`') {
      pos = skipBacktickSpan(text, pos);
      continue;
    }

    if (isValidClosingDelimiter(text, pos, start, delim)) {
      return pos;
    }

    pos += 1;
  }

  return -1;
}

const DELIMITERS = ['***', '___', '**', '__', '~~', '*', '_'] as const;

function pushText(tokens: InlineToken[], str: string) {
  if (!str) {
    return;
  }

  const prev = tokens.at(-1);

  if (prev?.type === 'text') {
    prev.text += str;
  } else {
    tokens.push({ type: 'text', text: str });
  }
}

function tryTokenizeCodeSpan(src: string, pos: number, tokens: InlineToken[]) {
  let run = 1;

  while (pos + run < src.length && src[pos + run] === '`') {
    run += 1;
  }

  const closeIdx = findExactBackticks(src, pos + run, run);

  if (closeIdx === -1) {
    pushText(tokens, src.slice(pos, pos + run));

    return pos + run;
  }

  let code = src.slice(pos + run, closeIdx).replace(/\n/g, ' ');

  if (code.length >= 2 && code.startsWith(' ') && code.endsWith(' ') && /[^ ]/.test(code)) {
    code = code.slice(1, -1);
  }

  tokens.push({ type: 'code', text: code });

  return closeIdx + run;
}

function tryTokenizeImage(src: string, pos: number, tokens: InlineToken[]) {
  if (pos + 1 >= src.length || src[pos + 1] !== '[') {
    return null;
  }

  const closeBracket = findClosingBracket(src, pos + 1);

  if (closeBracket === -1 || src[closeBracket + 1] !== '(') {
    return null;
  }

  const parsed = parseLinkDestAndTitle(src, closeBracket + 1);

  if (!parsed) {
    return null;
  }

  const alt = src.slice(pos + 2, closeBracket);
  const safeHref = sanitizeLinkHref(parsed.dest);

  if (safeHref.startsWith('/')) {
    tokens.push({ type: 'image', src: safeHref, alt, title: parsed.title });
  } else if (safeHref) {
    tokens.push({
      type: 'link',
      href: safeHref,
      title: parsed.title,
      children: [{ type: 'text', text: alt || safeHref }],
    });
  } else {
    pushText(tokens, src.slice(pos, parsed.endParenIdx + 1));
  }

  return parsed.endParenIdx + 1;
}

function tryTokenizeLink(src: string, pos: number, depth: number, tokens: InlineToken[]) {
  const closeBracket = findClosingBracket(src, pos);

  if (closeBracket === -1 || src[closeBracket + 1] !== '(') {
    return null;
  }

  const parsed = parseLinkDestAndTitle(src, closeBracket + 1);

  if (!parsed) {
    return null;
  }

  const label = src.slice(pos + 1, closeBracket);
  const safeHref = sanitizeLinkHref(parsed.dest);

  if (safeHref) {
    tokens.push({
      type: 'link',
      href: safeHref,
      title: parsed.title,
      children: tokenizeInlineMarkdown(label, { depth: depth + 1, insideLink: true }),
    });
  } else {
    pushText(tokens, src.slice(pos, parsed.endParenIdx + 1));
  }

  return parsed.endParenIdx + 1;
}

function tryTokenizeAngleAutolink(src: string, pos: number, tokens: InlineToken[]) {
  const tail = src.slice(pos);
  const urlAuto = /^<(https?:\/\/[^\s<>]+|mailto:[^\s<>]+)>/i.exec(tail);

  if (urlAuto) {
    const safeHref = sanitizeLinkHref(urlAuto[1]);

    if (safeHref) {
      tokens.push({
        type: 'link',
        href: safeHref,
        title: '',
        children: [{ type: 'text', text: urlAuto[1] }],
      });

      return pos + urlAuto[0].length;
    }
  }

  const mailAuto = /^<([a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,})>/.exec(tail);

  if (mailAuto) {
    const safeHref = sanitizeLinkHref(`mailto:${mailAuto[1]}`);

    if (safeHref) {
      tokens.push({
        type: 'link',
        href: safeHref,
        title: '',
        children: [{ type: 'text', text: mailAuto[1] }],
      });

      return pos + mailAuto[0].length;
    }
  }

  return null;
}

function tryTokenizeBareHttp(src: string, pos: number, tokens: InlineToken[]) {
  const prev = pos > 0 ? src[pos - 1] : '';

  if (/[a-zA-Z0-9]/.test(prev)) {
    return null;
  }

  const m = /^https?:\/\/[^\s<>"'`]+/i.exec(src.slice(pos));

  if (!m) {
    return null;
  }

  const candidate = trimTrailingURLPunctuation(m[0]);
  const afterScheme = candidate.replace(/^https?:\/\//i, '');

  if (afterScheme.length === 0 || !/[a-zA-Z0-9]/.test(afterScheme[0])) {
    return null;
  }

  const safeHref = sanitizeLinkHref(candidate);

  if (!safeHref) {
    return null;
  }

  tokens.push({
    type: 'link',
    href: safeHref,
    title: '',
    children: [{ type: 'text', text: candidate }],
  });

  return pos + candidate.length;
}

function tryTokenizeBareWww(src: string, pos: number, tokens: InlineToken[]) {
  const prev = pos > 0 ? src[pos - 1] : '';

  if (prev && /[a-zA-Z0-9./@]/.test(prev)) {
    return null;
  }

  const m = /^www\.[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)+(?:[/?#][^\s<>"'`]*)?/i.exec(src.slice(pos));

  if (!m) {
    return null;
  }

  const candidate = trimTrailingURLPunctuation(m[0]);
  const safeHref = sanitizeLinkHref(`https://${candidate}`);

  if (!safeHref) {
    return null;
  }

  tokens.push({
    type: 'link',
    href: safeHref,
    title: '',
    children: [{ type: 'text', text: candidate }],
  });

  return pos + candidate.length;
}

function pushDelimiterToken(
  tokens: InlineToken[],
  delim: (typeof DELIMITERS)[number],
  children: InlineToken[]
) {
  if (delim === '***' || delim === '___') {
    tokens.push({ type: 'strong', children: [{ type: 'em', children }] });
  } else if (delim === '**' || delim === '__') {
    tokens.push({ type: 'strong', children });
  } else if (delim === '~~') {
    tokens.push({ type: 'del', children });
  } else {
    tokens.push({ type: 'em', children });
  }
}

function tryTokenizeDelimiter(
  src: string,
  pos: number,
  depth: number,
  insideLink: boolean,
  tokens: InlineToken[]
) {
  for (const delim of DELIMITERS) {
    if (!src.startsWith(delim, pos)) {
      continue;
    }

    const prev = pos > 0 ? src[pos - 1] : '';
    const next = pos + delim.length < src.length ? src[pos + delim.length] : '';

    if (isWhitespace(next) || (delim[0] === '_' && isWordChar(prev))) {
      continue;
    }

    const closeIdx = findClosingDelimiter(src, pos + delim.length, delim);

    if (closeIdx === -1) {
      continue;
    }

    const inner = src.slice(pos + delim.length, closeIdx);
    const children = tokenizeInlineMarkdown(inner, { depth: depth + 1, insideLink });
    pushDelimiterToken(tokens, delim, children);

    return closeIdx + delim.length;
  }

  return null;
}

function stepInlineToken(
  src: string,
  pos: number,
  depth: number,
  insideLink: boolean,
  tokens: InlineToken[]
) {
  const ch = src[pos];

  if (ch === '\n') {
    tokens.push({ type: 'br' });

    return pos + 1;
  }

  if (ch === '\\' && pos + 1 < src.length && ESCAPABLE_CHARS.has(src[pos + 1])) {
    pushText(tokens, src[pos + 1]);

    return pos + 2;
  }

  if (ch === '`') {
    return tryTokenizeCodeSpan(src, pos, tokens);
  }

  if (ch === '!') {
    const nextPos = tryTokenizeImage(src, pos, tokens);

    if (nextPos !== null) {
      return nextPos;
    }
  }

  if (!insideLink) {
    const linkOrAuto = tryTokenizeLinkOrAuto(src, pos, ch, depth, tokens);

    if (linkOrAuto !== null) {
      return linkOrAuto;
    }
  }

  const delimNext = tryTokenizeDelimiter(src, pos, depth, insideLink, tokens);

  if (delimNext !== null) {
    return delimNext;
  }

  pushText(tokens, ch);

  return pos + 1;
}

function tryTokenizeLinkOrAuto(
  src: string,
  pos: number,
  ch: string,
  depth: number,
  tokens: InlineToken[]
) {
  if (ch === '[') {
    return tryTokenizeLink(src, pos, depth, tokens);
  }

  if (ch === '<') {
    return tryTokenizeAngleAutolink(src, pos, tokens);
  }

  if (ch === 'h' || ch === 'H') {
    return tryTokenizeBareHttp(src, pos, tokens);
  }

  if (ch === 'w' || ch === 'W') {
    return tryTokenizeBareWww(src, pos, tokens);
  }

  return null;
}

/**
 * Tokenize inline markdown (code spans, emphasis, strikethrough, escapes, links, images, and autolinks).
 */
export function tokenizeInlineMarkdown(
  text: string | null | undefined,
  opts: TokenizeInlineOptions = {}
) {
  const src = text ?? '';

  if (!src) {
    return [];
  }

  const depth = opts.depth || 0;
  const insideLink = Boolean(opts.insideLink);

  if (depth > 8) {
    return [{ type: 'text', text: src }] satisfies InlineToken[];
  }

  const tokens: InlineToken[] = [];
  let pos = 0;

  while (pos < src.length) {
    pos = stepInlineToken(src, pos, depth, insideLink, tokens);
  }

  return tokens;
}

const FENCE_RE = /^ {0,3}(`{3,}|~{3,})([^\n]*)$/;
const HEADING_RE = /^ {0,3}(#{1,6})(?:[ \t]+(.*)|[ \t]*)$/;
const HR_RE = /^ {0,3}(?:(\*[ \t]*){3,}|(-[ \t]*){3,}|(_[ \t]*){3,})$/;
const BLOCKQUOTE_RE = /^ {0,3}> ?(.*)$/;
const UL_RE = /^( *)([-*+])(?:[ \t]+(.*)|[ \t]*)$/;
const OL_RE = /^( *)(\d{1,9})([.)])(?:[ \t]+(.*)|[ \t]*)$/;
const TASK_RE = /^\[([ xX])\](?:[ \t]+(.*)|[ \t]*)$/;

function matchFenceOpen(line: string) {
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

function matchListItem(line: string) {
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

function isTableStart(lines: string[], idx: number) {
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

function isBlockStarter(lines: string[], idx: number) {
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

function cleanParagraphLineBreak(line: string) {
  if (line.endsWith('\\')) {
    return line.slice(0, -1);
  }

  return line.replace(/[ \t]{2,}$/, '');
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

function parseListBlock(lines: string[], startIdx: number) {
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

    const innerBlocks = parseMarkdownBlocks(collected.bodyLines.join('\n'));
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

function parseFencedCodeBlock(lines: string[], startIdx: number, fence: FenceOpen) {
  const codeLines: string[] = [];
  let i = startIdx + 1;

  while (i < lines.length) {
    const closeLine = lines[i];
    const m = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(closeLine);

    if (m && m[1][0] === fence.char && m[1].length >= fence.len) {
      i += 1;
      break;
    }

    codeLines.push(closeLine);
    i += 1;
  }

  return {
    block: { type: 'code', lang: fence.lang, code: codeLines.join('\n') } satisfies CodeBlock,
    nextIdx: i,
  };
}

function parseBlockquoteBlock(lines: string[], startIdx: number) {
  const quoteLines: string[] = [];
  let i = startIdx;

  while (i < lines.length) {
    const qm = BLOCKQUOTE_RE.exec(lines[i]);

    if (!qm) {
      break;
    }

    quoteLines.push(qm[1]);
    i += 1;
  }

  return {
    block: {
      type: 'blockquote',
      children: parseMarkdownBlocks(quoteLines.join('\n')),
    } satisfies BlockquoteBlock,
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

function parseTableBlock(lines: string[], startIdx: number) {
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

function parseParagraphBlock(lines: string[], startIdx: number) {
  const paraLines: string[] = [];
  let i = startIdx;

  while (i < lines.length) {
    if (lines[i].trim() === '') {
      break;
    }

    if (paraLines.length > 0 && isBlockStarter(lines, i)) {
      break;
    }

    paraLines.push(cleanParagraphLineBreak(lines[i]));
    i += 1;
  }

  return {
    block: {
      type: 'paragraph',
      children: tokenizeInlineMarkdown(paraLines.join('\n')),
    } satisfies ParagraphBlock,
    nextIdx: i,
  };
}

function parseNextBlock(lines: string[], i: number) {
  const line = lines[i];

  if (line.trim() === '') {
    return { block: null, nextIdx: i + 1 };
  }

  const fence = matchFenceOpen(line);

  if (fence) {
    return parseFencedCodeBlock(lines, i, fence);
  }

  const heading = HEADING_RE.exec(line);

  if (heading) {
    const headingText = (heading[2] || '').replace(/[ \t]+#+[ \t]*$/, '').replace(/^#+[ \t]*$/, '');

    return {
      block: {
        type: 'heading',
        level: heading[1].length,
        children: tokenizeInlineMarkdown(headingText),
      } satisfies HeadingBlock,
      nextIdx: i + 1,
    };
  }

  if (HR_RE.test(line)) {
    return { block: { type: 'hr' } satisfies HrBlock, nextIdx: i + 1 };
  }

  if (BLOCKQUOTE_RE.test(line)) {
    return parseBlockquoteBlock(lines, i);
  }

  if (isTableStart(lines, i)) {
    const parsedTable = parseTableBlock(lines, i);

    if (parsedTable) {
      return parsedTable;
    }
  }

  if (matchListItem(line)) {
    const { block, nextIdx } = parseListBlock(lines, i);

    return { block, nextIdx: nextIdx > i ? nextIdx : i + 1 };
  }

  return parseParagraphBlock(lines, i);
}

/**
 * Parse markdown text into block AST nodes.
 */
export function parseMarkdownBlocks(raw: string | null | undefined) {
  const text = (raw ?? '').replace(/\r\n?/g, '\n');

  if (!text) {
    return [];
  }

  const lines = text.split('\n');
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const parsed = parseNextBlock(lines, i);

    if (parsed.block) {
      blocks.push(parsed.block);
    }

    i = parsed.nextIdx;
  }

  return blocks;
}

function findUnclosedFence(lines: string[]) {
  let openFence: FenceOpen | null = null;

  for (const line of lines) {
    if (!openFence) {
      openFence = matchFenceOpen(line);
      continue;
    }

    const m = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(line);

    if (m && m[1][0] === openFence.char && m[1].length >= openFence.len) {
      openFence = null;
    }
  }

  return openFence;
}

function scanInlineCodeTick(tailLine: string, pos: number) {
  let run = 1;

  while (pos + run < tailLine.length && tailLine[pos + run] === '`') {
    run += 1;
  }

  const closeIdx = findExactBackticks(tailLine, pos + run, run);

  return closeIdx === -1
    ? { openTickLen: run, nextPos: pos }
    : { openTickLen: 0, nextPos: closeIdx + run };
}

function nextBoldState(tailLine: string, pos: number, inBold: boolean) {
  if (!tailLine.startsWith('**', pos)) {
    return null;
  }

  const prev = pos > 0 ? tailLine[pos - 1] : '';
  const next = pos + 2 < tailLine.length ? tailLine[pos + 2] : '';

  if (!(inBold || isWhitespace(next))) {
    return true;
  }

  if (inBold && !isWhitespace(prev)) {
    return false;
  }

  return null;
}

function findDanglingInlineSuffix(tailLine: string) {
  let pos = 0;
  let openTickLen = 0;
  let inBold = false;

  while (pos < tailLine.length) {
    const ch = tailLine[pos];

    if (ch === '\\' && pos + 1 < tailLine.length) {
      pos += 2;
      continue;
    }

    if (ch === '`') {
      const tick = scanInlineCodeTick(tailLine, pos);

      if (tick.openTickLen > 0) {
        openTickLen = tick.openTickLen;
        break;
      }

      pos = tick.nextPos;
      continue;
    }

    const boldToggle = nextBoldState(tailLine, pos, inBold);

    if (boldToggle !== null) {
      inBold = boldToggle;
      pos += 2;
      continue;
    }

    pos += 1;
  }

  return `${openTickLen === 1 ? '`' : ''}${inBold ? '**' : ''}`;
}

/**
 * Close dangling fenced code blocks, inline code ticks, or bold markers while streaming markdown.
 */
export function stabilizeStreamingMarkdown(raw: string | null | undefined) {
  const text = (raw ?? '').replace(/\r\n?/g, '\n');

  if (!text) {
    return '';
  }

  const lines = text.split('\n');
  const openFence = findUnclosedFence(lines);

  if (openFence) {
    const needsNL = text.endsWith('\n') ? '' : '\n';

    return `${text}${needsNL}${openFence.char.repeat(openFence.len)}`;
  }

  let tailIdx = lines.length - 1;

  while (tailIdx > 0 && lines[tailIdx] === '') {
    tailIdx -= 1;
  }

  const tailLine = lines[tailIdx];

  if (!tailLine) {
    return text;
  }

  const suffix = findDanglingInlineSuffix(tailLine);

  if (!suffix) {
    return text;
  }

  lines[tailIdx] = `${tailLine}${suffix}`;

  return lines.join('\n');
}
