import { describe, expect, it } from 'vitest';
import { briefingLinkGroupFor, countBriefingLinks, groupBriefingLinks } from './briefingLinks';

describe('groupBriefingLinks', () => {
  it('groups provider links by provider and web/RSS links by site', () => {
    const groups = groupBriefingLinks([
      { rel: 'source', provider: 'github', label: 'PR #12', url: 'https://github.com/o/r/pull/12' },
      {
        rel: 'source',
        provider: 'rss',
        label: 'WAL internals',
        url: 'https://www.example.com/wal',
      },
      {
        rel: 'source',
        provider: 'github',
        label: 'CI run',
        url: 'https://github.com/o/r/actions/runs/9',
      },
      { rel: 'source', provider: 'rss', label: 'GC pauses', url: 'https://blog.dev/gc' },
      {
        rel: 'web',
        provider: 'web',
        label: 'Checkpoint notes',
        url: 'https://example.com/checkpoints',
      },
    ]);

    expect(groups.map((g) => [g.label, g.entries.map((e) => e.fullLabel)])).toEqual([
      ['GitHub', ['PR #12', 'CI run']],
      ['example.com', ['WAL internals', 'Checkpoint notes']],
      ['blog.dev', ['GC pauses']],
    ]);
    expect(countBriefingLinks(groups)).toBe(5);
  });

  it('deduplicates by URL, drops unsafe links, and keeps full labels untruncated', () => {
    const longLabel = 'A very long article title that is well past the forty character chip limit';

    const groups = groupBriefingLinks([
      { provider: 'rss', label: longLabel, url: 'https://example.com/long' },
      { provider: 'rss', label: 'Duplicate', url: 'https://example.com/long' },
      { provider: 'rss', label: 'Unsafe', url: 'http://example.com/plain' },
    ]);

    expect(groups).toHaveLength(1);
    expect(groups[0].entries).toHaveLength(1);
    expect(groups[0].entries[0].fullLabel).toBe(longLabel);
    expect(groups[0].entries[0].link.url).toBe('https://example.com/long');
  });

  it('uses the URL path when a label is missing or generic', () => {
    const groups = groupBriefingLinks([
      { provider: 'web', label: 'Open', url: 'https://example.com/docs/setup/' },
    ]);

    expect(groups[0].entries[0].fullLabel).toBe('example.com/docs/setup');
  });

  it('falls back to an Other group when no host is available', () => {
    expect(briefingLinkGroupFor({ provider: 'web', url: '' })).toEqual({
      key: 'other',
      label: 'Other links',
    });
    expect(
      briefingLinkGroupFor({ provider: 'slack', url: 'https://x.slack.com/archives/C1' })
    ).toEqual({
      key: 'provider:slack',
      label: 'Slack',
    });
  });
});
