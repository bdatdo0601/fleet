export const ESCAPABLE_CHARS = new Set(Array.from('!"#$%&\'()*+,-./:;<=>?@[\\]^_`{|}~'));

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

export interface LinkDestAndTitle {
  dest: string;
  title: string;
  endParenIdx: number;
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

export function isWordChar(ch: string) {
  return Boolean(ch && /[a-zA-Z0-9_]/.test(ch));
}

export function isWhitespace(ch: string) {
  return !ch || /\s/.test(ch);
}

export function expandTabs(str: string) {
  return str.replace(/\t/g, '  ');
}

export function leadingIndent(line: string) {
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

export function stripIndent(line: string, cols: number) {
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

export function trimTrailingURLPunctuation(raw: string) {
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

export function findExactBackticks(text: string, start: number, count: number) {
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

export function skipBacktickSpan(text: string, pos: number) {
  let run = 1;

  while (pos + run < text.length && text[pos + run] === '`') {
    run += 1;
  }

  const closeTicks = findExactBackticks(text, pos + run, run);

  return closeTicks !== -1 ? closeTicks + run : pos + run;
}

export function findClosingBracket(text: string, openIdx: number) {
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

export function parseLinkDestAndTitle(text: string, openParenIdx: number) {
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
