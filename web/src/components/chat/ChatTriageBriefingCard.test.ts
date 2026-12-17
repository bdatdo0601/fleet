// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatTriageBriefingCard
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, isNumber, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import ChatTriageBriefingCard from './ChatTriageBriefingCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('ChatTriageBriefingCard', () => {
  it('resolves items independently and focuses spawned topic without affecting siblings', async () => {
    const captured: Array<{
      id: string;
      action: string;
      message_id: unknown;
      scope?: unknown;
      on_timeout?: unknown;
    }> = [];

    testServer.use(
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        captured.push({
          id,
          action,
          message_id: body.message_id,
          scope: body.scope,
          on_timeout: body.on_timeout,
        });

        if (action === 'open_thread') {
          return HttpResponse.json({
            ok: true,
            action,
            digest_id: id,
            channel_id: 'general',
            topic_id: 'top-pr-77',
            topic_slug: 'pr-77-review',
          });
        }

        if (action === 'ignore_events') {
          return HttpResponse.json({
            ok: true,
            action,
            hours: Number(body.hours ?? 4),
            digest_id: id,
          });
        }

        return HttpResponse.json({ ok: true, action, digest_id: id });
      }),
      http.get('/v1/assistant/digest/:id/trace', () =>
        HttpResponse.json({
          decisions: [
            {
              id: 7,
              stage: 'notify',
              outcome: 'notify',
              actor_type: 'jev',
              actor_id: 'notify_gate',
              reason: 'actionability: user needs to reply',
              channel_id: 'general',
              created_at: '2026-12-12T20:00:00Z',
            },
          ],
        })
      )
    );

    const onFocusTopic = vi.fn();

    render(ToastContainer);
    render(ChatTriageBriefingCard, {
      props: {
        title: 'Triage Briefing (2 items)',
        messageId: 901,
        onFocusTopic,
        data: {
          items: [
            {
              digest_id: 'dg-brief-1',
              category: 'github',
              severity: 'warn',
              title: 'PR #77 review needed',
              summary: 'Check API contract changes.',
              external_links: [
                {
                  rel: 'source',
                  provider: 'github',
                  label: 'PR #77',
                  url: 'https://github.com/org/repo/pull/77',
                },
              ],
              status: 'open',
              channel_id: 'general',
            },
            {
              digest_id: 'dg-brief-2',
              category: 'slack',
              severity: 'info',
              title: 'Team lunch thread',
              ignore_item_target: 'slack:team:lunch:123',
              summary: 'Picking spot for Friday.',
              external_links: [
                {
                  rel: 'source',
                  provider: 'slack',
                  label: 'Slack #lunch',
                  url: 'https://acme.slack.com/archives/C2/p1',
                  app_urls: { default: 'slack://channel?team=T1&id=C2' },
                },
              ],
              status: 'open',
              channel_id: 'general',
            },
          ],
        },
      },
    });

    await screen.findByText('Triage Briefing');
    expect(screen.queryByText('Triage Briefing (2 items)')).toBeNull();
    expect(screen.queryByText('info')).toBeNull();
    await screen.findByText('warn');
    await screen.findByText('PR #77 review needed');
    await screen.findByText('Team lunch thread');
    expect(screen.getByRole('link', { name: /^PR #77/ }).getAttribute('href')).toBe(
      'https://github.com/org/repo/pull/77'
    );
    const slackApp = screen.getByRole('link', { name: 'Slack #lunch (Open in app)' });
    expect(slackApp.getAttribute('href')).toBe('slack://channel?team=T1&id=C2');
    expect(slackApp.getAttribute('target')).toBeNull();

    const traceBtns = screen.getAllByRole('button', { name: 'Trace' });
    expect(traceBtns).toHaveLength(2);
    await fireEvent.click(traceBtns[0]);
    await screen.findByText('actionability: user needs to reply');

    const openBtns = screen.getAllByRole('button', { name: 'Open thread' });
    expect(openBtns).toHaveLength(2);
    await fireEvent.click(openBtns[0]);

    await waitFor(() => {
      expect(captured).toHaveLength(1);
    });
    expect(captured[0]).toEqual({
      id: 'dg-brief-1',
      action: 'open_thread',
      message_id: 901,
      scope: undefined,
      on_timeout: undefined,
    });
    expect(onFocusTopic).toHaveBeenCalledWith('top-pr-77');

    const slugBtn = await screen.findByRole('button', { name: '$pr-77-review' });
    await fireEvent.click(slugBtn);
    expect(onFocusTopic).toHaveBeenCalledTimes(2);

    const ignoreBtns = screen.getAllByRole('button', { name: 'Mute this item' });
    expect(ignoreBtns).toHaveLength(1);
    await fireEvent.click(ignoreBtns[0]);

    await waitFor(() => {
      expect(captured).toHaveLength(2);
    });
    expect(captured[1]).toEqual({
      id: 'dg-brief-2',
      action: 'ignore_events',
      message_id: 901,
      scope: 'item',
      on_timeout: undefined,
    });
    await screen.findByText('Ignored');
    expect(screen.queryByText('Picking spot for Friday.')).toBeNull();
  });

  it('groups FYI items separately from Action needed, supports Defer, scoped Mute, Done all, and Mark all done', async () => {
    const captured: Array<{
      id: string;
      action: string;
      hours?: unknown;
      scope?: unknown;
      on_timeout?: unknown;
    }> = [];

    testServer.use(
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        captured.push({
          id,
          action,
          hours: body.hours,
          scope: body.scope,
          on_timeout: body.on_timeout,
        });

        return HttpResponse.json({
          ok: true,
          action,
          digest_id: id,
          hours: isNumber(body.hours) ? body.hours : 0,
          scope: getStringProp(body, 'scope') || undefined,
          on_timeout: getStringProp(body, 'on_timeout') || undefined,
        });
      })
    );

    render(ToastContainer);
    render(ChatTriageBriefingCard, {
      props: {
        title: 'Triage Briefing (4 items)',
        messageId: 902,
        data: {
          items: [
            {
              digest_id: 'dg-act-1',
              category: 'github',
              severity: 'error',
              subject: 'github:org/repo#99',
              title: 'Production build failing',
              summary: 'Main branch CI failed',
              status: 'open',
              channel_id: 'general',
              group_key: 'github:org/repo',
              group_label: 'github · org/repo',
              urgency: 'action',
              ignore_item_target: 'github:org/repo#99',
              ignore_source_target: 'github.*',
            },
            {
              digest_id: 'dg-fyi-1',
              category: 'slack',
              severity: 'info',
              subject: 'slack:T1:C9:t1',
              title: 'Design sync notes',
              summary: 'Notes posted',
              status: 'open',
              channel_id: 'general',
              group_key: 'slack:T1:C9',
              group_label: 'slack · #design',
              urgency: 'fyi',
              ignore_item_target: 'slack:T1:C9:t1',
              ignore_source_target: 'slack:T1:C9*',
            },
            {
              digest_id: 'dg-fyi-2',
              category: 'slack',
              severity: 'info',
              subject: 'slack:T1:C9:t2',
              title: 'Icon tweak discussion',
              summary: 'SVG spacing updates',
              status: 'open',
              channel_id: 'general',
              group_key: 'slack:T1:C9',
              group_label: 'slack · #design',
              urgency: 'fyi',
              ignore_item_target: 'slack:T1:C9:t2',
              ignore_source_target: 'slack:T1:C9*',
            },
            {
              digest_id: 'dg-fyi-3',
              category: 'slack',
              severity: 'info',
              subject: 'slack:T1:C9:t3',
              title: 'Lunch poll reminder',
              summary: 'Vote by noon',
              status: 'open',
              channel_id: 'general',
              group_key: 'slack:T1:C9',
              group_label: 'slack · #design',
              urgency: 'fyi',
              ignore_item_target: 'slack:T1:C9:t3',
              ignore_source_target: 'slack:T1:C9*',
            },
          ],
        },
      },
    });

    await screen.findByText(/Action needed \(1\)/);
    await screen.findByText('Production build failing');
    await screen.findByText('slack · #design');
    expect(screen.queryByText('Design sync notes')).toBeNull();
    await screen.findByRole('button', { name: 'Mark all done' });

    const deferCarets = screen.getAllByRole('button', { name: 'More Defer actions' });
    await fireEvent.click(deferCarets[0]);
    await fireEvent.click(screen.getByRole('menuitem', { name: /Defer to next briefing/ }));
    await waitFor(() => {
      expect(captured).toContainEqual({
        id: 'dg-act-1',
        action: 'defer',
        hours: undefined,
        scope: undefined,
        on_timeout: 'briefing',
      });
    });
    await screen.findByText('Deferred');

    await fireEvent.click(screen.getByRole('button', { name: /slack · #design/ }));
    await screen.findByText('Design sync notes');

    const itemMuteBtns = screen.getAllByRole('button', { name: 'Mute this item' });
    await fireEvent.click(itemMuteBtns[0]);
    await waitFor(() => {
      expect(captured).toContainEqual({
        id: 'dg-fyi-1',
        action: 'ignore_events',
        hours: 24,
        scope: 'item',
        on_timeout: undefined,
      });
    });

    const muteCarets = screen.getAllByRole('button', { name: 'More Mute this item actions' });
    await fireEvent.click(muteCarets[0]);
    await fireEvent.click(
      screen.getByRole('menuitem', { name: /Briefing only for source \(24h\)/ })
    );
    await waitFor(() => {
      expect(captured).toContainEqual({
        id: 'dg-fyi-2',
        action: 'ignore_events',
        hours: 24,
        scope: 'briefing_only',
        on_timeout: undefined,
      });
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Done all' }));
    await waitFor(() => {
      expect(captured).toContainEqual({
        id: 'dg-fyi-3',
        action: 'done',
        hours: undefined,
        scope: undefined,
        on_timeout: undefined,
      });
    });
  });
});
