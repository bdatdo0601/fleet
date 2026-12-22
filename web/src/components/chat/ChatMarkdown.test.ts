import { cleanup, render, screen } from '@testing-library/svelte';
import { marked } from 'marked';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ChatMarkdown from './ChatMarkdown.svelte';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('ChatMarkdown', () => {
  it('renders CommonMark and GFM blocks and inline formatting without HTML injection', () => {
    const md = [
      '## Overview',
      '',
      'Text with **strong**, *italic*, ~~old~~, `inline()`, line  \nbreak, and [docs](https://example.com/docs "Docs").',
      '',
      '![local](/img/chart.png "Chart") and ![remote](https://cdn.example/pixel.png)',
      '',
      '[bad-js](javascript:alert(1)) [bad-vbs](vbscript:msgbox(1)) [bad-data](data:text/html,<b>x</b>)',
      '',
      '<img src=x onerror="alert(1)">',
      '',
      '> Nested quote',
      '',
      '3. Third item',
      '4. Fourth item',
      '   - Nested bullet',
      '',
      '---',
      '',
      '```go',
      'fmt.Println("ok")',
      '```',
      '',
      '| Name | Count | Align |',
      '| :--- | :---: | ---: |',
      '| alpha | 10 | right |',
    ].join('\n');

    const { container } = render(ChatMarkdown, { props: { content: md } });

    expect(screen.getByRole('heading', { level: 2, name: 'Overview' })).toBeTruthy();
    expect(container.querySelector('strong')?.textContent).toBe('strong');
    expect(container.querySelector('em')?.textContent).toBe('italic');
    expect(container.querySelector('del')?.textContent).toBe('old');
    expect(container.querySelector('code.inline-code')?.textContent).toBe('inline()');
    expect(container.querySelector('br')).not.toBeNull();
    expect(container.querySelector('hr.chat-hr')).not.toBeNull();
    expect(container.querySelector('blockquote.chat-quote')?.textContent).toContain('Nested quote');

    const ol = container.querySelector('ol.chat-list');

    expect(ol?.getAttribute('start')).toBe('3');
    expect(container.querySelector('ul.chat-list')?.textContent).toContain('Nested bullet');

    const localImg = container.querySelector('img.chat-md-img');

    expect(localImg?.getAttribute('src')).toBe('/img/chart.png');
    expect(localImg?.getAttribute('alt')).toBe('local');
    expect(container.querySelectorAll('img')).toHaveLength(1);

    const remoteLink = screen.getByRole('link', { name: 'remote' });

    expect(remoteLink.getAttribute('href')).toBe('https://cdn.example/pixel.png');

    expect(container.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(container.querySelector('a[href^="vbscript:"]')).toBeNull();
    expect(container.querySelector('a[href^="data:"]')).toBeNull();
    expect(container.querySelector('img[onerror]')).toBeNull();
    expect(container.textContent).toContain('<img src=x onerror="alert(1)">');

    expect(container.querySelector('.chat-code-lang')?.textContent).toBe('go');
    expect(container.querySelector('pre.code-block code')?.textContent).toBe('fmt.Println("ok")');
    expect(container.querySelector('.chat-code-copy')).not.toBeNull();

    const headers = container.querySelectorAll('th');

    expect(headers[0]?.className).toContain('text-left');
    expect(headers[1]?.className).toContain('text-center');
    expect(headers[2]?.className).toContain('text-right');
  });

  it('streams incrementally without re-lexing settled leading blocks and drops caret on completion', async () => {
    const lexSpy = vi.spyOn(marked, 'lexer');

    const { container, rerender } = render(ChatMarkdown, {
      props: {
        content: '# Live Output\n\nSettled block.\n\n**Typing',
        streaming: true,
      },
    });

    expect(container.querySelector('.chat-stream-caret')).not.toBeNull();
    expect(container.querySelector('strong')?.textContent).toBe('Typing');

    lexSpy.mockClear();

    await rerender({
      content: '# Live Output\n\nSettled block.\n\n**Typing more** text',
      streaming: true,
    });

    expect(lexSpy).toHaveBeenCalledTimes(1);
    expect(lexSpy.mock.calls[0]?.[0]).toBe('**Typing more** text');
    expect(container.querySelector('strong')?.textContent).toBe('Typing more');

    await rerender({
      content: '# Live Output\n\nSettled block.\n\n**Typing more** text',
      streaming: false,
    });

    expect(container.querySelector('.chat-stream-caret')).toBeNull();
  });
});
