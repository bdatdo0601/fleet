import { Lexer, type MarkedToken, marked, type Token, type Tokens } from 'marked';

export type MarkdownToken = MarkedToken;

type FenceOpen = { char: string; len: number };

const LEX_OPTIONS = { gfm: true, breaks: false } as const;
const FENCE_OPEN_RE = /^ {0,3}(`{3,}|~{3,})([^\n]*)$/;
const FENCE_CLOSE_RE = /^ {0,3}(`{3,}|~{3,})[ \t]*$/;
const LIST_START_RE = /^ {0,3}(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)/;
const REF_DEF_RE = /^ {0,3}\[[^\]]+\]:/;

const MARKED_TYPES = new Set(
  'blockquote br checkbox code codespan def del em escape heading hr html image link list list_item paragraph space strong table text'.split(
    ' '
  )
);

function isMarkedToken(tok: Token): tok is MarkedToken {
  return MARKED_TYPES.has(tok.type);
}

export function toMarkedTokens(tokens: readonly Token[] | undefined) {
  return tokens ? tokens.filter(isMarkedToken) : [];
}

export function toBlockTokens(tokens: readonly Token[] | undefined) {
  return toMarkedTokens(tokens).filter(
    (t) =>
      t.type !== 'space' &&
      t.type !== 'def' &&
      t.type !== 'checkbox' &&
      (t.type !== 'html' || t.text.trim().length > 0)
  );
}

export function extractCodeLang(lang: string | undefined) {
  return (lang ?? '').trim().split(/\s+/)[0] || 'code';
}

export function splitListItemContent(item: Tokens.ListItem) {
  let inline: MarkedToken[] = [];
  const blocks: MarkedToken[] = [];

  for (const child of toBlockTokens(item.tokens)) {
    if (inline.length === 0 && (child.type === 'text' || child.type === 'paragraph')) {
      inline = child.tokens?.length ? toMarkedTokens(child.tokens) : [child];
      continue;
    }

    blocks.push(child);
  }

  return { checked: item.task ? Boolean(item.checked) : null, inline, blocks };
}

function hasControlChar(s: string) {
  return Array.from(s).some((ch) => ch.charCodeAt(0) <= 0x1f || ch.charCodeAt(0) === 0x7f);
}

function validateUrlScheme(s: string, colonIdx: number) {
  const scheme = s.slice(0, colonIdx).toLowerCase();

  if (scheme === 'http' || scheme === 'https') {
    return s.slice(colonIdx + 1).startsWith('//') && s.length > colonIdx + 3 ? s : '';
  }

  return scheme === 'mailto' && s.length > 7 ? s : '';
}

/** Sanitize link/image hrefs: block javascript:/data:/vbscript:, allow http(s), mailto, #, /, and safe relative paths. */
export function sanitizeLinkHref(rawUrl: string | null | undefined) {
  let s = (rawUrl ?? '').trim();

  if (s.startsWith('<') && s.endsWith('>')) {
    s = s.slice(1, -1).trim();
  }

  if (!s || /[\s\\]/.test(s) || hasControlChar(s)) {
    return '';
  }

  if (s.startsWith('#')) {
    return s;
  }

  if (s.startsWith('/')) {
    return s.startsWith('//') ? '' : s;
  }

  const colonIdx = s.indexOf(':');
  const firstDelim = s.search(/[/?#]/);

  if (colonIdx === 0) {
    return '';
  }

  return colonIdx > 0 && (firstDelim === -1 || colonIdx < firstDelim)
    ? validateUrlScheme(s, colonIdx)
    : s;
}

export function tokenizeInlineMarkdown(raw: string | null | undefined) {
  const text = (raw ?? '').replace(/\r\n?/g, '\n');

  return text ? toMarkedTokens(Lexer.lexInline(text, LEX_OPTIONS)) : [];
}

export function parseMarkdownBlocks(raw: string | null | undefined) {
  const text = (raw ?? '').replace(/\r\n?/g, '\n');

  return text ? toBlockTokens(marked.lexer(text, LEX_OPTIONS)) : [];
}

function nextFenceState(line: string, openFence: FenceOpen | null) {
  if (openFence) {
    const m = FENCE_CLOSE_RE.exec(line);

    return m && m[1][0] === openFence.char && m[1].length >= openFence.len ? null : openFence;
  }

  const m = FENCE_OPEN_RE.exec(line);

  return !m || (m[1][0] === '`' && m[2].includes('`'))
    ? null
    : ({ char: m[1][0], len: m[1].length } satisfies FenceOpen);
}

function hasDanglingBold(text: string) {
  let inBold = false;

  for (const m of text.matchAll(/\*\*/g)) {
    const prev = m.index > 0 ? text[m.index - 1] : '';
    const next = text[m.index + 2] ?? '';

    if (!inBold && next && !/\s/.test(next)) {
      inBold = true;
    } else if (inBold && prev && !/\s/.test(prev)) {
      inBold = false;
    }
  }

  return inBold;
}

function findDanglingInlineSuffix(tailLine: string) {
  const unescaped = tailLine.replace(/\\./g, '');
  let openRun = 0;
  let lastClose = 0;
  let outsideCode = '';

  for (const m of unescaped.matchAll(/`+/g)) {
    if (openRun === 0) {
      outsideCode += unescaped.slice(lastClose, m.index);
      openRun = m[0].length;
    } else if (m[0].length === openRun) {
      openRun = 0;
      lastClose = m.index + m[0].length;
    }
  }

  if (openRun === 0) {
    outsideCode += unescaped.slice(lastClose);
  }

  return `${openRun === 1 ? '`' : ''}${hasDanglingBold(outsideCode) ? '**' : ''}`;
}

/** Close dangling code fences, inline backticks, or bold markers while streaming. */
export function stabilizeStreamingMarkdown(raw: string | null | undefined) {
  const text = (raw ?? '').replace(/\r\n?/g, '\n');

  if (!text) {
    return '';
  }

  const lines = text.split('\n');
  let openFence: FenceOpen | null = null;

  for (const line of lines) {
    openFence = nextFenceState(line, openFence);
  }

  if (openFence) {
    return `${text}${text.endsWith('\n') ? '' : '\n'}${openFence.char.repeat(openFence.len)}`;
  }

  const tailLine = lines.findLast((line) => line.length > 0);
  const suffix = tailLine ? findDanglingInlineSuffix(tailLine) : '';

  return suffix ? text.replace(/\n*$/, (nl) => `${suffix}${nl}`) : text;
}

function isContinuationLine(line: string, inList: boolean) {
  return (
    line.startsWith('  ') ||
    line.startsWith('\t') ||
    REF_DEF_RE.test(line) ||
    (inList && LIST_START_RE.test(line))
  );
}

function findSettledSplitIndex(tail: string) {
  let openFence: FenceOpen | null = null;
  let seen = false;
  let inList = false;
  let blank = false;
  let splitIdx = 0;
  let offset = 0;

  for (const line of tail.split('\n')) {
    if (openFence) {
      openFence = nextFenceState(line, openFence);
      seen = true;
      blank = false;
    } else if (!line.trim()) {
      blank = blank || seen;
    } else {
      if (blank && !isContinuationLine(line, inList)) {
        splitIdx = offset;
        inList = false;
      }

      blank = false;
      openFence = nextFenceState(line, null);
      inList = !openFence && (inList || LIST_START_RE.test(line) || line.startsWith('    '));
      seen = true;
    }

    offset += line.length + 1;
  }

  return splitIdx;
}

/** Create a streaming parser that memoizes settled leading blocks so deltas only lex the tail. */
export function createStreamingMarkdownParser() {
  let settledPrefix = '';
  let settledBlocks: MarkedToken[] = [];
  let lastInput: string | null = null;
  let lastBlocks: MarkedToken[] = [];

  return {
    parse(raw: string | null | undefined) {
      const text = (raw ?? '').replace(/\r\n?/g, '\n');

      if (text === lastInput) {
        return lastBlocks;
      }

      if (!text.startsWith(settledPrefix)) {
        settledPrefix = '';
        settledBlocks = [];
      }

      let tail = text.slice(settledPrefix.length);
      const splitIdx = findSettledSplitIndex(tail);

      if (splitIdx > 0) {
        settledBlocks = [...settledBlocks, ...parseMarkdownBlocks(tail.slice(0, splitIdx))];
        settledPrefix += tail.slice(0, splitIdx);
        tail = tail.slice(splitIdx);
      }

      const tailBlocks = tail ? parseMarkdownBlocks(stabilizeStreamingMarkdown(tail)) : [];
      lastInput = text;
      lastBlocks = settledBlocks.length > 0 ? [...settledBlocks, ...tailBlocks] : tailBlocks;

      return lastBlocks;
    },
  };
}
