import {
  ESCAPABLE_CHARS,
  findClosingBracket,
  findExactBackticks,
  type InlineToken,
  isWhitespace,
  isWordChar,
  parseLinkDestAndTitle,
  sanitizeLinkHref,
  skipBacktickSpan,
  type TokenizeInlineOptions,
  trimTrailingURLPunctuation,
} from './markdownSanitize';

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
