// @vitest-environment node
import { describe, expect, it } from 'vitest';
import type { ChatMessage } from '../types';
import {
  extractDigestSummaryItems,
  groupChatMessages,
  summarizeActivityGroup,
} from './activityGroups';

describe('activityGroups', () => {
  it('groups consecutive digest_summary and bg_worker messages while leaving briefing_seed and chat messages separate', () => {
    const msgs: ChatMessage[] = [
      { id: 1, role: 'user', content: 'hello' },
      {
        id: 2,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-1:1',
        content: 'Triaged 1 digest · 1 deferred',
        created_at: '2026-12-23T04:04:00Z',
      },
      {
        id: 3,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-2:2',
        content: 'Triaged 2 digests · 1 briefed, 1 deferred',
        created_at: '2026-12-23T04:11:00Z',
      },
      {
        id: 4,
        role: 'assistant',
        source: 'bg_worker',
        external_id: 'worker:briefing_recheck:3|briefing:br-1',
        content: 'Checked 1 item',
        created_at: '2026-12-23T04:12:00Z',
      },
      {
        id: 5,
        role: 'assistant',
        source: 'briefing_seed',
        external_id: 'briefing:br-1',
        content: 'Seed',
      },
      {
        id: 6,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-3:4',
        content: 'Triaged 1 digest · 1 escalated',
      },
    ];

    const grouped = groupChatMessages(msgs);
    expect(grouped).toHaveLength(4);
    expect(grouped[0].kind).toBe('message');
    expect(grouped[1].kind).toBe('activity_group');
    expect(grouped[2].kind).toBe('message');
    expect(grouped[3].kind).toBe('message');

    if (grouped[1].kind !== 'activity_group') {
      throw new Error('Expected activity_group');
    }

    const summary = summarizeActivityGroup(grouped[1].messages);
    expect(summary.label).toBe('Activity · 3');
    expect(summary.summary).toContain('3 digests');
    expect(summary.summary).toContain('1 worker check');
    expect(summary.summary).toContain('1 briefed');
    expect(summary.summary).toContain('2 deferred');
  });

  it('decodes structured digest_summary_items widgets safely', () => {
    const msg: ChatMessage = {
      id: 10,
      role: 'assistant',
      source: 'digest_summary',
      widgets: [
        {
          kind: 'digest_summary_items',
          data: {
            items: [
              {
                digest_id: 'dg-99',
                category: 'github',
                title: 'CI failed on main',
                outcome: 'escalated',
                reason: 'unit test timeout',
              },
            ],
          },
        },
      ],
    };

    const items = extractDigestSummaryItems(msg);
    expect(items).toEqual([
      {
        digest_id: 'dg-99',
        briefing_id: undefined,
        category: 'github',
        title: 'CI failed on main',
        subject: undefined,
        outcome: 'escalated',
        reason: 'unit test timeout',
      },
    ]);
  });
});
