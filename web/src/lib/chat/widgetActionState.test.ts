// @vitest-environment node
import { describe, expect, it } from 'vitest';
import {
  decodeChatWidgets,
  earliestWidgetExpiryDelayMs,
  isWidgetActionChoiceSelected,
  resolveEffectiveWidgetActionState,
} from './widgetActionState';

describe('widgetActionState', () => {
  it('resolves open, overdue-open, selected, superseded, resolved, and expired states', () => {
    const now = Date.parse('2026-12-09T12:00:00Z');

    expect(resolveEffectiveWidgetActionState(undefined, now)).toMatchObject({
      interactive: true,
      status: 'open',
    });

    expect(
      resolveEffectiveWidgetActionState({ status: 'open', expires_at: '2026-12-09T12:10:00Z' }, now)
    ).toMatchObject({
      interactive: true,
      status: 'open',
    });

    expect(
      resolveEffectiveWidgetActionState({ status: 'open', expires_at: '2026-12-09T11:59:59Z' }, now)
    ).toMatchObject({
      interactive: false,
      status: 'expired',
      badgeText: 'Expired',
      badgeVariant: 'warn',
    });

    expect(
      resolveEffectiveWidgetActionState(
        { status: 'selected', selected_label: 'Deploy', selected_index: 0 },
        now
      )
    ).toMatchObject({
      interactive: false,
      status: 'selected',
      badgeText: 'Selected: Deploy',
      badgeVariant: 'ok',
    });

    expect(
      resolveEffectiveWidgetActionState({ status: 'resolved', reason: 'Topic resolved' }, now)
    ).toMatchObject({
      interactive: false,
      status: 'resolved',
      badgeText: 'Topic resolved',
      badgeVariant: 'ok',
    });

    expect(
      resolveEffectiveWidgetActionState(
        { status: 'superseded', reason: 'Superseded by follow-up reply' },
        now
      )
    ).toMatchObject({
      interactive: false,
      status: 'superseded',
      badgeText: 'Superseded',
      detailText: 'Superseded by follow-up reply',
    });
  });

  it('computes earliest future widget expiry delay and ignores past or terminal states', () => {
    const now = Date.parse('2026-12-09T12:00:00Z');

    expect(
      earliestWidgetExpiryDelayMs(
        [
          {
            widget: {
              kind: 'choices',
              action_state: { status: 'selected', expires_at: '2026-12-09T12:01:00Z' },
            },
          },
          {
            widget: {
              kind: 'choices',
              action_state: { status: 'open', expires_at: '2026-12-09T11:50:00Z' },
            },
          },
          {
            widget: {
              kind: 'choices',
              action_state: { status: 'open', expires_at: '2026-12-09T12:05:00Z' },
            },
          },
          {
            widget: {
              kind: 'choices',
              action_state: { status: 'open', expires_at: '2026-12-09T12:02:00Z' },
            },
          },
        ],
        now
      )
    ).toBe(120_000);

    expect(
      earliestWidgetExpiryDelayMs(
        [{ widget: { kind: 'choices', action_state: { status: 'open' } } }],
        now
      )
    ).toBeNull();
  });

  it('matches selected choice by button_id, selected_index, or label and decodes action_state', () => {
    const byIdx = resolveEffectiveWidgetActionState({
      status: 'selected',
      selected_label: 'Retry',
      selected_index: 1,
    });

    expect(isWidgetActionChoiceSelected(byIdx, 0, 'Retry')).toBe(false);
    expect(isWidgetActionChoiceSelected(byIdx, 1, 'Retry')).toBe(true);

    const byBtn = resolveEffectiveWidgetActionState({
      status: 'selected',
      selected_label: 'Deploy',
      button_id: 'btn-deploy',
    });

    expect(isWidgetActionChoiceSelected(byBtn, -1, 'Deploy', 'btn-deploy')).toBe(true);
    expect(isWidgetActionChoiceSelected(byBtn, -1, 'Deploy', 'btn-other')).toBe(false);

    const decoded = decodeChatWidgets([
      {
        kind: 'choices',
        title: 'Options',
        action_state: {
          status: 'selected',
          selected_label: 'Snooze',
          selected_index: 0,
        },
      },
    ]);

    expect(decoded).toHaveLength(1);
    expect(decoded[0]?.action_state).toEqual({
      status: 'selected',
      selected_label: 'Snooze',
      selected_index: 0,
    });
  });
});
