// @vitest-environment node
import { describe, expect, it } from 'vitest';

import {
  EMBED_CONTEXT_MESSAGE_TYPE,
  embedContextKey,
  formatEmbedContextLabel,
  isAllowedEmbedOrigin,
  parseEmbedContextMessage,
} from './embedContext';

describe('isAllowedEmbedOrigin', () => {
  it('allows same-origin, datbdo.com subdomains, and localhost', () => {
    expect(isAllowedEmbedOrigin('https://fleet.datbdo.com', 'https://fleet.datbdo.com')).toBe(true);
    expect(isAllowedEmbedOrigin('https://datbdo.com', 'https://fleet.datbdo.com')).toBe(true);
    expect(
      isAllowedEmbedOrigin('https://bigboi.fleet.datbdo.com', 'https://fleet.datbdo.com')
    ).toBe(true);
    expect(isAllowedEmbedOrigin('http://localhost:7810', 'https://fleet.datbdo.com')).toBe(true);
    expect(isAllowedEmbedOrigin('http://127.0.0.1:4321', 'https://fleet.datbdo.com')).toBe(true);
  });

  it('rejects untrusted, null, or downgrade origins', () => {
    expect(isAllowedEmbedOrigin('https://evil.example', 'https://fleet.datbdo.com')).toBe(false);
    expect(isAllowedEmbedOrigin('https://notdatbdo.com', 'https://fleet.datbdo.com')).toBe(false);
    expect(isAllowedEmbedOrigin('http://datbdo.com', 'https://fleet.datbdo.com')).toBe(false);
    expect(isAllowedEmbedOrigin('null', 'https://fleet.datbdo.com')).toBe(false);
  });
});

describe('parseEmbedContextMessage', () => {
  it('parses valid messages, sanitizes unsafe URLs and control chars', () => {
    const parsed = parseEmbedContextMessage(
      {
        origin: 'https://bigboi.fleet.datbdo.com',
        source: null,
        data: {
          type: EMBED_CONTEXT_MESSAGE_TYPE,
          context: {
            plugin: 'big-boi\n',
            view: 'blog-editor',
            title: ' Draft:\tHello\nWorld ',
            url: 'javascript:alert(1)',
            entity_id: 'go-ssg',
            metadata: { published: false, words: 420 },
          },
        },
      },
      'https://fleet.datbdo.com'
    );

    expect(parsed.handled).toBe(true);
    expect(parsed.context).toEqual({
      plugin: 'big-boi',
      view: 'blog-editor',
      title: 'Draft: Hello World',
      entity_id: 'go-ssg',
      metadata: { published: false, words: 420 },
    });
    expect(embedContextKey(parsed.context)).toBe('big-boi|blog-editor|go-ssg||Draft: Hello World');

    if (!parsed.context) {
      throw new Error('expected parsed context');
    }

    expect(formatEmbedContextLabel(parsed.context)).toBe('big-boi/blog-editor: Draft: Hello World');
  });

  it('clears context when null and ignores untrusted origins or unrelated messages', () => {
    const cleared = parseEmbedContextMessage(
      {
        origin: 'https://datbdo.com',
        source: null,
        data: { type: EMBED_CONTEXT_MESSAGE_TYPE, context: null },
      },
      'https://fleet.datbdo.com'
    );

    expect(cleared).toEqual({ handled: true, context: null });

    const rejectedOrigin = parseEmbedContextMessage(
      {
        origin: 'https://evil.example',
        source: null,
        data: { type: EMBED_CONTEXT_MESSAGE_TYPE, context: { title: 'Spoof' } },
      },
      'https://fleet.datbdo.com'
    );

    expect(rejectedOrigin).toEqual({ handled: false, context: null });

    const unrelated = parseEmbedContextMessage(
      {
        origin: 'https://datbdo.com',
        source: null,
        data: { type: 'other:event' },
      },
      'https://fleet.datbdo.com'
    );

    expect(unrelated).toEqual({ handled: false, context: null });
  });
});
