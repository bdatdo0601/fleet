import { describe, expect, it } from 'vitest';
import type { ChatMessage } from '../types';
import {
  formatCostUsd,
  formatMessageFooter,
  formatMessageUsageTitle,
  formatTokenCount,
} from './messages';

describe('formatTokenCount', () => {
  it.each([
    [0, '0'],
    [999, '999'],
    [1000, '1k'],
    [1234, '1.2k'],
    [12_345, '12.3k'],
    [99_960, '100k'],
    [123_456, '123k'],
    [999_499, '999k'],
    [999_500, '1M'],
    [1_234_567, '1.2M'],
  ])('formats %d as %s', (n, want) => {
    expect(formatTokenCount(n)).toBe(want);
  });
});

describe('formatCostUsd', () => {
  it('scales precision with magnitude', () => {
    expect(formatCostUsd(3.4567)).toBe('$3.46');
    expect(formatCostUsd(0.012_34)).toBe('$0.012');
    expect(formatCostUsd(0.000_123)).toBe('$0.0001');
  });
});

describe('formatMessageFooter', () => {
  const base = {
    id: 1,
    role: 'assistant',
    model: 'anthropic/claude-sonnet-5.5',
    content: 'ok',
    prompt_tokens: 12_345,
    cached_tokens: 10_000,
    completion_tokens: 3456,
    cost_usd: 0.012_34,
  } satisfies ChatMessage;

  it('renders compact in/out tokens, cache share, and cost', () => {
    expect(formatMessageFooter(base, { includeIdentity: false })).toBe(
      '12.3k/3.5k tok · 81% cached · $0.012'
    );
  });

  it('omits the cache share when nothing was cached', () => {
    expect(formatMessageFooter({ ...base, cached_tokens: 0 }, { includeIdentity: false })).toBe(
      '12.3k/3.5k tok · $0.012'
    );
  });

  it('keeps full-precision usage in the tooltip text', () => {
    expect(formatMessageUsageTitle(base)).toBe(
      'anthropic/claude-sonnet-5.5\n12345 in (10000 cached) / 3456 out tokens\n$0.012340'
    );
    expect(formatMessageUsageTitle({ id: 2, role: 'assistant', content: 'x' })).toBe('');
  });
});
