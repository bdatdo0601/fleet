// @vitest-environment node
import { describe, expect, it } from 'vitest';
import {
  briefingSummaryAddsDetail,
  briefLineForItem,
  distinctBriefingFacts,
  distinctOpenLoops,
  formatBriefingPlainText,
  truncateAtWord,
} from './briefingText';

const base = {
  brief_line: '',
  title: '',
  summary: '',
  group_label: '',
  facts: undefined,
  open_loops: undefined,
  suggested_action: '',
  external_links: undefined,
};

describe('briefLineForItem', () => {
  it('prefers a specific brief line', () => {
    expect(briefLineForItem({ ...base, brief_line: 'Release blocked on e2e', title: 'x' })).toBe(
      'Release blocked on e2e'
    );
  });

  it('cuts long generic Slack summaries on a word boundary', () => {
    const summary = 'deploy pipeline stalled '.repeat(10);
    const line = briefLineForItem({ ...base, title: 'Slack message in #ops', summary });

    expect(line.length).toBeLessThanOrEqual(120);
    expect(line.endsWith('…')).toBe(true);
    expect(
      line
        .slice(0, -1)
        .split(' ')
        .every((w) => ['deploy', 'pipeline', 'stalled'].includes(w))
    ).toBe(true);
  });
});

describe('truncateAtWord', () => {
  it('returns short text unchanged', () => {
    expect(truncateAtWord('  short   text ', 40)).toBe('short text');
  });
});

describe('briefingSummaryAddsDetail', () => {
  it('hides summaries that only repeat the headline', () => {
    expect(briefingSummaryAddsDetail('Release blocked on e2e.', 'Release blocked on e2e')).toBe(
      false
    );
    expect(briefingSummaryAddsDetail('', 'Release blocked')).toBe(false);
  });

  it('shows summaries that add detail', () => {
    expect(
      briefingSummaryAddsDetail(
        'Release blocked on e2e. The login test failed three times.',
        'Release blocked on e2e'
      )
    ).toBe(true);
  });
});

describe('distinctBriefingFacts', () => {
  it('drops facts that repeat the headline, summary, or each other', () => {
    expect(
      distinctBriefingFacts(
        [
          'Release blocked',
          'Build #41 failed',
          'build #41 failed!',
          'test-go and lint-go still running in CI',
          'Alice owns fix',
        ],
        'Release blocked',
        'CI run is in progress with test-go and lint-go still running.'
      )
    ).toEqual(['Build #41 failed', 'Alice owns fix']);
  });
});

describe('distinctOpenLoops', () => {
  it('keeps newest wording, prioritizes user owner, and drops suggestedAction restatements', () => {
    expect(
      distinctOpenLoops(
        [
          {
            ask: 'Confirm remaining jobs (test-go, lint-go, build) pass in run 5063',
            owner: 'other',
          },
          { ask: 'Approve production deploy before freeze', owner: 'user' },
          { ask: 'Wait for remaining CI jobs and squash merge', owner: 'other' },
          { ask: 'Confirm test-go, lint-go and build pass in run 5063', owner: 'other' },
          { ask: 'Approve production deploy', owner: 'other' },
        ],
        { suggestedAction: 'No action needed; wait for remaining CI jobs and squash merge to land' }
      )
    ).toEqual([
      { ask: 'Approve production deploy', owner: 'user' },
      { ask: 'Confirm test-go, lint-go and build pass in run 5063', owner: 'other' },
    ]);
  });
});

describe('formatBriefingPlainText', () => {
  it('renders headline, summary, facts, loops, next step, and links', () => {
    const text = formatBriefingPlainText({
      ...base,
      brief_line: 'Release blocked on e2e',
      summary: 'The login test failed three times since Friday.',
      facts: ['Build #41 failed'],
      open_loops: [{ ask: 'Approve rerun', owner: 'user', by: 'Fri' }],
      suggested_action: 'Rerun the suite',
      external_links: [{ label: 'CI run', url: 'https://ci.example.com/41' }],
    });

    expect(text).toBe(
      [
        'Release blocked on e2e',
        '',
        'The login test failed three times since Friday.',
        '',
        '- Build #41 failed',
        '',
        'Open loops:',
        '- [user] Approve rerun (Fri)',
        '',
        'Next: Rerun the suite',
        '',
        'Links:',
        '- CI run: https://ci.example.com/41',
      ].join('\n')
    );
  });
});
