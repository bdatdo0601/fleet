import {
  BLOCKQUOTE_RE,
  type BlockquoteBlock,
  type CodeBlock,
  type FenceOpen,
  HEADING_RE,
  type HeadingBlock,
  HR_RE,
  type HrBlock,
  isBlockStarter,
  isTableStart,
  type ListBlock,
  type ListItem,
  type MarkdownBlock,
  matchFenceOpen,
  matchListItem,
  type ParagraphBlock,
  parseListBlock,
  parseTableBlock,
  type TableAlignment,
  type TableBlock,
} from './markdownBlocks';
import { tokenizeInlineMarkdown } from './markdownInline';
import {
  type BrToken,
  type CodeToken,
  type DelToken,
  type EmToken,
  findExactBackticks,
  type ImageToken,
  type InlineToken,
  isWhitespace,
  type LinkToken,
  type StrongToken,
  sanitizeLinkHref,
  type TextToken,
  type TokenizeInlineOptions,
} from './markdownSanitize';

export {
  type BlockquoteBlock,
  type BrToken,
  type CodeBlock,
  type CodeToken,
  type DelToken,
  type EmToken,
  type HeadingBlock,
  type HrBlock,
  type ImageToken,
  type InlineToken,
  type LinkToken,
  type ListBlock,
  type ListItem,
  type MarkdownBlock,
  type ParagraphBlock,
  parseMarkdownBlocks,
  type StrongToken,
  sanitizeLinkHref,
  stabilizeStreamingMarkdown,
  type TableAlignment,
  type TableBlock,
  type TextToken,
  type TokenizeInlineOptions,
  tokenizeInlineMarkdown,
};

function cleanParagraphLineBreak(line: string) {
  if (line.endsWith('\\')) {
    return line.slice(0, -1);
  }

  return line.replace(/[ \t]{2,}$/, '');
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
    const { block, nextIdx } = parseListBlock(lines, i, parseMarkdownBlocks);

    return { block, nextIdx: nextIdx > i ? nextIdx : i + 1 };
  }

  return parseParagraphBlock(lines, i);
}

/**
 * Parse markdown text into block AST nodes.
 */
function parseMarkdownBlocks(raw: string | null | undefined) {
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
function stabilizeStreamingMarkdown(raw: string | null | undefined) {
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
