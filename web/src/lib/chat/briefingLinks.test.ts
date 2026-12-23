// @vitest-environment node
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
      ['GitHub', ['PR #12', 'CI Run']],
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

  it('keeps distinct destinations for matching labels without exposing query strings', () => {
    const groups = groupBriefingLinks([
      { provider: 'github', label: 'PR #7', url: 'https://github.com/o/a/pull/7' },
      { provider: 'github', label: 'PR #7', url: 'https://github.com/o/b/pull/7' },
      { provider: 'web', label: 'Report', url: 'https://example.com/report?id=1' },
      { provider: 'web', label: 'Report', url: 'https://example.com/report?id=2' },
      { provider: 'web', label: 'Report', url: 'https://example.com/report?id=2' },
    ]);

    expect(groups.flatMap((group) => group.entries.map((entry) => entry.fullLabel))).toEqual([
      'PR #7 · github.com/o/a/pull/7',
      'PR #7 · github.com/o/b/pull/7',
      'Report · #1',
      'Report · #2',
    ]);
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

  it('collapses generic GitHub CI job links into one run link and disambiguates multiple runs', () => {
    const singleRun = groupBriefingLinks([
      { provider: 'github', label: 'CI', url: 'https://github.com/o/r/actions/runs/5063/job/1' },
      { provider: 'github', label: 'CI', url: 'https://github.com/o/r/actions/runs/5063/job/2' },
      {
        provider: 'github',
        label: 'CI Run',
        url: 'https://github.com/o/r/actions/runs/5063/job/3',
      },
      {
        provider: 'github',
        label: 'lint-go',
        url: 'https://github.com/o/r/actions/runs/5063/job/4',
      },
      { provider: 'github', label: 'GitHub', url: 'https://github.com/o/r/pull/274' },
      { provider: 'github', label: 'Open', url: 'https://github.com/o/r/issues/12' },
    ]);

    expect(
      singleRun.map((g) => [g.label, g.entries.map((e) => [e.fullLabel, e.resolved.webHref])])
    ).toEqual([
      [
        'GitHub',
        [
          ['CI Run', 'https://github.com/o/r/actions/runs/5063'],
          ['lint-go', 'https://github.com/o/r/actions/runs/5063/job/4'],
          ['PR #274', 'https://github.com/o/r/pull/274'],
          ['Issue #12', 'https://github.com/o/r/issues/12'],
        ],
      ],
    ]);

    const multiRun = groupBriefingLinks([
      { provider: 'github', label: 'CI', url: 'https://github.com/o/r/actions/runs/100/job/1' },
      { provider: 'github', label: 'CI', url: 'https://github.com/o/r/actions/runs/200/job/2' },
    ]);

    expect(multiRun[0].entries.map((e) => e.fullLabel)).toEqual(['CI run #100', 'CI run #200']);
  });
});
