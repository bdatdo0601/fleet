// @vitest-environment node
import { marked } from 'marked';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  createStreamingMarkdownParser,
  extractCodeLang,
  parseMarkdownBlocks,
  sanitizeLinkHref,
  splitListItemContent,
  stabilizeStreamingMarkdown,
  tokenizeInlineMarkdown,
} from './markdown';

afterEach(() => {
  vi.restoreAllMocks();
});

describe('sanitizeLinkHref', () => {
  it('blocks javascript:, data:, vbscript:, unknown schemes, control chars, and protocol-relative URLs', () => {
    const blocked = [
      '',
      '   ',
      'javascript:alert(1)',
      'JAVASCRIPT:alert(1)',
      'javascript://comment%0aalert(1)',
      'data:text/html,<script>alert(1)</script>',
      'data:image/svg+xml;base64,PHN2Zz4=',
      'vbscript:msgbox(1)',
      'file:///etc/passwd',
      'ftp://example.com/file',
      '//evil.example/path',
      '/\\evil.example/path',
      'java\tscript:alert(1)',
      'java\nscript:alert(1)',
      'https://evil.example/a\x00b',
      'http://',
      'https://',
      'mailto:',
      ':leading-colon',
    ];

    for (const url of blocked) {
      expect(sanitizeLinkHref(url), `expected "${url}" to be blocked`).toBe('');
    }
  });

  it('permits http(s), mailto, fragments, root-relative, and safe relative paths', () => {
    const allowed: [string, string][] = [
      ['https://example.com/docs?q=1#top', 'https://example.com/docs?q=1#top'],
      ['http://localhost:8080/health', 'http://localhost:8080/health'],
      ['<https://example.com/wrapped>', 'https://example.com/wrapped'],
      ['mailto:ops@example.com', 'mailto:ops@example.com'],
      ['#release-notes', '#release-notes'],
      ['/assets/diagram.png', '/assets/diagram.png'],
      ['./docs/guide.md', './docs/guide.md'],
      ['../README.md', '../README.md'],
      ['docs/guide.md?section=1:2', 'docs/guide.md?section=1:2'],
    ];

    for (const [input, expected] of allowed) {
      expect(sanitizeLinkHref(input), `expected "${input}" to be allowed`).toBe(expected);
    }
  });
});

describe('parseMarkdownBlocks & tokenizeInlineMarkdown', () => {
  it('parses GFM blocks cleanly and filters space/def tokens', () => {
    const md = [
      '# Title',
      '',
      'Paragraph with **bold**, *em*, ~~del~~, and `code`.',
      '',
      '---',
      '',
      '> Quoted text',
      '',
      '```ts title=demo',
      'const x = 1;',
      '```',
      '',
      '- [x] Done',
      '- [ ] Pending',
      '',
      '| Col A | Col B |',
      '| :--- | ---: |',
      '| 1 | 2 |',
      '',
      '[ref]: https://example.com',
    ].join('\n');

    const blocks = parseMarkdownBlocks(md);
    const types = blocks.map((b) => b.type);

    expect(types).toEqual(['heading', 'paragraph', 'hr', 'blockquote', 'code', 'list', 'table']);

    const codeBlock = blocks.find((b) => b.type === 'code');

    expect(codeBlock ? extractCodeLang(codeBlock.lang) : '').toBe('ts');

    const listBlock = blocks.find((b) => b.type === 'list');

    if (listBlock?.type !== 'list') {
      throw new Error('Expected list block');
    }

    const firstItem = splitListItemContent(listBlock.items[0]);
    const secondItem = splitListItemContent(listBlock.items[1]);

    expect(firstItem.checked).toBe(true);
    expect(secondItem.checked).toBe(false);
    expect(firstItem.inline.length).toBeGreaterThan(0);
  });

  it('tokenizes inline markdown including escapes, breaks, links, and raw HTML as tokens', () => {
    const tokens = tokenizeInlineMarkdown('Hi \\*there\\*  \n`a < b` [ok](https://example.com)');
    const types = tokens.map((t) => t.type);

    expect(types).toContain('escape');
    expect(types).toContain('br');
    expect(types).toContain('codespan');
    expect(types).toContain('link');
  });
});

describe('stabilizeStreamingMarkdown', () => {
  it('closes unclosed backtick and tilde code fences', () => {
    expect(stabilizeStreamingMarkdown('```ts\nconst a = 1;')).toBe('```ts\nconst a = 1;\n```');
    expect(stabilizeStreamingMarkdown('~~~~bash\necho hi\n')).toBe('~~~~bash\necho hi\n~~~~');
  });

  it('closes dangling single inline backticks and bold markers while respecting escapes and multi-ticks', () => {
    expect(stabilizeStreamingMarkdown('Running `npm test')).toBe('Running `npm test`');
    expect(stabilizeStreamingMarkdown('Status: **building')).toBe('Status: **building**');
    expect(stabilizeStreamingMarkdown('Status: **building `app')).toBe(
      'Status: **building `app`**'
    );
    expect(stabilizeStreamingMarkdown('Done ``code with ` inside`` ok')).toBe(
      'Done ``code with ` inside`` ok'
    );
    expect(stabilizeStreamingMarkdown('Escaped \\`tick and \\**stars')).toBe(
      'Escaped \\`tick and \\**stars'
    );
    expect(stabilizeStreamingMarkdown('Trailing **bold\n\n')).toBe('Trailing **bold**\n\n');
  });
});

describe('createStreamingMarkdownParser', () => {
  it('memoizes settled leading blocks so streaming deltas only lex the unsettled tail', () => {
    const lexSpy = vi.spyOn(marked, 'lexer');
    const parser = createStreamingMarkdownParser();

    const step1 = parser.parse('# Release Notes\n\nFirst paragraph.\n\nSecond');

    expect(step1.map((b) => b.type)).toEqual(['heading', 'paragraph', 'paragraph']);

    const settledHeading = step1[0];
    const settledFirstPara = step1[1];

    lexSpy.mockClear();

    const step2 = parser.parse('# Release Notes\n\nFirst paragraph.\n\nSecond paragraph growing');

    expect(lexSpy).toHaveBeenCalledTimes(1);
    expect(lexSpy.mock.calls[0]?.[0]).toBe('Second paragraph growing');
    expect(step2[0]).toBe(settledHeading);
    expect(step2[1]).toBe(settledFirstPara);

    lexSpy.mockClear();

    const repeat = parser.parse('# Release Notes\n\nFirst paragraph.\n\nSecond paragraph growing');

    expect(lexSpy).not.toHaveBeenCalled();
    expect(repeat).toBe(step2);
  });

  it('does not split on blank lines inside open code fences or between loose list items', () => {
    const parser = createStreamingMarkdownParser();

    const inFence = parser.parse('```ts\nconst a = 1;\n\nconst b = 2;');

    expect(inFence).toHaveLength(1);
    expect(inFence[0]?.type).toBe('code');

    const looseList = parser.parse('- first\n\n- second');

    expect(looseList).toHaveLength(1);
    expect(looseList[0]?.type).toBe('list');

    expect(looseList[0]?.type === 'list' ? looseList[0].items.length : -1).toBe(2);

    const afterList = parser.parse('- first\n\n- second\n\nDone.');

    expect(afterList.map((b) => b.type)).toEqual(['list', 'paragraph']);
  });

  it('resets cleanly when content changes non-monotonically', () => {
    const parser = createStreamingMarkdownParser();

    parser.parse('Block A\n\nBlock B');
    const replaced = parser.parse('Completely different\n\nContent');

    expect(replaced.map((b) => b.type)).toEqual(['paragraph', 'paragraph']);
    expect(replaced[0]?.type === 'paragraph' ? replaced[0].text : '').toBe('Completely different');
  });
});
