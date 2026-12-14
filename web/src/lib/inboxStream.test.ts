import { describe, expect, it } from 'vitest';
import { buildInboxStreamItems, filterAndSortInboxStream, parseTimestampMs } from './inboxStream';

describe('inboxStream', () => {
  const approvals = [
    {
      id: 'apr-1',
      tool_name: 'host_exec',
      summary: 'Run deploy script',
      channel_id: 'work',
      created_at: '2026-04-12T10:00:00Z',
    },
  ];

  const sessions = [
    {
      session_id: 'ag-wait',
      title: 'Fix auth token',
      provider: 'claude',
      state: 'waiting_permission',
      updated_at: '2026-04-12T11:00:00Z',
    },
    {
      session_id: 'ag-idle',
      title: 'Refactor sidebar',
      provider: 'codex',
      state: 'idle',
      updated_at: '2026-04-12T12:00:00Z',
    },
  ];

  const topics = [
    {
      topic_id: 'top-1',
      title: 'Review release checklist',
      channel_id: 'general',
      attention_state: 'waiting',
      updated_at: '2026-04-12T09:00:00Z',
    },
  ];

  const digest = [
    {
      id: 'dig-1',
      title: 'GitHub CI green on main',
      summary: 'All workflows passed',
      source: 'github',
      status: 'open',
      updated_at: '2026-04-12T13:00:00Z',
    },
    {
      id: 'dig-2',
      title: 'Old newsletter',
      source: 'gmail',
      status: 'handled',
      read_at: '2026-04-12T08:00:00Z',
      updated_at: '2026-04-12T08:00:00Z',
    },
  ];

  it('orders unified stream by priority tier then newest timestamp', () => {
    const items = buildInboxStreamItems({
      approvals,
      sessions,
      topics,
      digest,
    });

    const sorted = filterAndSortInboxStream(items, {
      typeFilter: 'all',
      query: '',
      sort: 'priority',
    });

    expect(sorted.map((item) => item.key)).toEqual([
      'approval:apr-1',
      'session:ag-wait',
      'topic:top-1',
      'session:ag-idle',
      'digest:dig-1',
      'digest:dig-2',
    ]);

    expect(sorted.find((item) => item.key === 'digest:dig-1')?.defaultExpanded).toBe(true);
    expect(sorted.find((item) => item.key === 'digest:dig-2')?.defaultExpanded).toBe(false);
    expect(sorted.find((item) => item.key === 'session:ag-idle')?.defaultExpanded).toBe(false);
  });

  it('filters by type and search query and sorts by newest or oldest', () => {
    const items = buildInboxStreamItems({
      approvals,
      sessions,
      topics,
      digest,
    });

    const newest = filterAndSortInboxStream(items, {
      typeFilter: 'all',
      query: '',
      sort: 'newest',
    });

    expect(newest[0].key).toBe('digest:dig-1');
    expect(newest.at(-1)?.key).toBe('digest:dig-2');

    const oldest = filterAndSortInboxStream(items, {
      typeFilter: 'all',
      query: '',
      sort: 'oldest',
    });

    expect(oldest[0].key).toBe('digest:dig-2');

    const onlySessions = filterAndSortInboxStream(items, {
      typeFilter: 'session',
      query: 'sidebar',
      sort: 'priority',
    });

    expect(onlySessions.map((item) => item.key)).toEqual(['session:ag-idle']);
  });

  it('returns 0 for missing or invalid timestamps', () => {
    expect(parseTimestampMs(undefined)).toBe(0);
    expect(parseTimestampMs('not-a-date')).toBe(0);
    expect(parseTimestampMs('2026-04-12T10:00:00Z')).toBeGreaterThan(0);
  });
});
