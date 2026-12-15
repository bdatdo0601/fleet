import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { createInitialChatViewState } from '../../lib/chat/chatActions';
import type { NormalizedScheduleItem } from '../../lib/chat/schedules';
import { appStore } from '../../lib/stores/app.svelte';
import type { AgentSession } from '../../lib/types';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ChatView from '../../views/ChatView.svelte';
import ChatSchedulesDrawer from './ChatSchedulesDrawer.svelte';
import ChatTopbar from './ChatTopbar.svelte';
import ScheduleCard from './schedules/ScheduleCard.svelte';
import SessionCard from './sessions/SessionCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  window.location.hash = '';
  localStorage.clear();
});

describe('Chat drawer cards, topbar select, and #events redirect', () => {
  it('prevents flex shrinking on ScheduleCard and SessionCard and enables scrolling in ChatSchedulesDrawer', () => {
    const scheduleItem: NormalizedScheduleItem = {
      id: 'timer-1',
      kind: 'timer',
      subkind: 'cron',
      title: 'Nightly check',
      description: 'Run diagnostics across fleet nodes',
      channel_id: 'general',
      topic_id: '',
      topic_slug: '',
      topic_title: '',
      enabled: true,
      status: 'active',
      cadence: 'Every day',
      cron_expr: '0 2 * * *',
      interval_seconds: 0,
      next_run_at: '2026-12-10T07:00:00Z',
      last_run_at: '',
      updated_at: '2026-12-09T10:00:00Z',
      expires_at: '',
      run_count: 1,
      max_runs: 0,
      model: '',
      match_query: '',
      settings_tab: '',
      raw: { id: 'timer-1', name: 'Nightly check', cron_expr: '0 2 * * *' },
    };

    const sessionItem: AgentSession = {
      session_id: 'sess-card-1',
      device: 'macbook',
      harness: 'claude',
      backend: 'rex',
      name: 'worker-1',
      repo: 'fleet',
      state: 'working',
      live: true,
      summary: 'Running build checks',
    };

    const { container: schedContainer } = render(ScheduleCard, {
      props: {
        item: scheduleItem,
        nowMs: Date.now(),
        isExpanded: false,
        isBusy: false,
        hasRunNow: false,
        onTogglePrompt: () => undefined,
        onTogglePauseResume: () => undefined,
        onRunNow: () => undefined,
        onEdit: () => undefined,
        onDeleteTimer: () => undefined,
        onDeleteWatch: () => undefined,
      },
    });

    const schedArticle = schedContainer.querySelector('article');
    expect(schedArticle?.classList.contains('shrink-0')).toBe(true);
    expect(schedArticle?.classList.contains('overflow-hidden')).toBe(true);

    const { container: sessContainer } = render(SessionCard, {
      props: {
        ag: sessionItem,
        deviceIPMap: {},
        resolvedPlatform: 'mac',
        attachOpen: false,
        detailsOpen: false,
        respondBusy: false,
        replyBusy: false,
        replyErr: undefined,
        draftText: '',
        artLoading: false,
        artErr: undefined,
        artEntry: undefined,
        onToggleAttach: () => undefined,
        onToggleDetails: () => undefined,
        onOpenRexAppNotice: () => undefined,
        onRespond: () => undefined,
        onSetDraft: () => undefined,
        onSubmitQuestionAnswer: () => Promise.resolve(),
        onSubmitFollowUp: () => Promise.resolve(),
        onReadArtifact: () => undefined,
        onRefresh: () => Promise.resolve(),
      },
    });

    const sessArticle = sessContainer.querySelector('article');
    expect(sessArticle?.classList.contains('shrink-0')).toBe(true);
    expect(sessArticle?.classList.contains('overflow-hidden')).toBe(true);

    const { container: drawerContainer } = render(ChatSchedulesDrawer, {
      props: {
        active: true,
        activeChannel: 'general',
        topics: [],
      },
    });

    const scrollPane = drawerContainer.querySelector('div.overflow-y-auto');
    expect(scrollPane?.classList.contains('min-h-0')).toBe(true);
  });

  it('omits #events from ChatTopbar channel select, removes vertical padding clipping, and exposes Event Stream menu item', async () => {
    const viewState = createInitialChatViewState();
    viewState.activeChannel = 'general';
    viewState.channels = [
      { id: 'general', title: '#general' },
      { id: 'work', title: '#work' },
      { id: 'events', title: '#events' },
    ];

    const navigated: string[] = [];

    render(ChatTopbar, {
      props: {
        viewState,
        drawerSummary: {
          count: 0,
          tone: 'none',
          topicsCount: 0,
          sessionsTone: 'none',
          sessionsCount: 0,
        },
        schedulesBadgeCount: 0,
        sandboxEnabled: false,
        isEventsFeed: false,
        activeTopicObj: null,
        onNavigate: (h: string) => {
          navigated.push(h);
        },
        onNewChannel: () => undefined,
        onOpenInbox: () => undefined,
        onToggleDrawer: () => undefined,
        onOpenWorkspace: () => undefined,
        onResetChannel: () => undefined,
        onBeforeOpenMoreMenu: () => undefined,
        onApplyModel: () => undefined,
        onChangeDetailVisibility: () => undefined,
        onOpenPermissions: () => undefined,
        onOpenJobsTab: () => undefined,
        onOpenSettings: () => undefined,
        onRevokeFrontierGrant: () => undefined,
        onRevokeAuthGrant: () => undefined,
        onClearFocusedTopic: () => undefined,
        onToggleFocusedTopicDone: () => undefined,
      },
    });

    const channelSelect = screen.getByLabelText('Channel');

    if (!(channelSelect instanceof HTMLSelectElement)) {
      throw new Error('channelSelect missing');
    }

    expect(channelSelect.classList.contains('py-0')).toBe(true);
    const values = [...channelSelect.options].map((o) => o.value);
    expect(values).toEqual(['general', 'work', '__new__']);
    expect(values).not.toContain('events');

    expect(screen.getByRole('button', { name: 'Live Briefing drawer' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Inbox & Digest' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Topics and Sessions drawer' })).toBeNull();

    await fireEvent.click(screen.getByLabelText('More chat options'));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Event Stream' }));
    expect(navigated).toEqual(['#overview/events']);
  });

  it('toggles per-topic approval policy from the focused topic bar', async () => {
    const viewState = createInitialChatViewState();
    viewState.activeChannel = 'general';
    viewState.focusedTopicID = 'top-focus-1';

    const toggled: Array<{ id: string; policy: string }> = [];

    render(ChatTopbar, {
      props: {
        viewState,
        drawerSummary: {
          count: 0,
          tone: 'none',
          topicsCount: 1,
          sessionsTone: 'none',
          sessionsCount: 0,
        },
        schedulesBadgeCount: 0,
        sandboxEnabled: false,
        isEventsFeed: false,
        activeTopicObj: {
          id: 'top-focus-1',
          channel_id: 'general',
          slug: 'release-gate',
          title: 'Release Gate',
          status: 'ongoing',
          approval_policy: 'auto',
        },
        onNavigate: () => undefined,
        onNewChannel: () => undefined,
        onOpenInbox: () => undefined,
        onToggleDrawer: () => undefined,
        onOpenWorkspace: () => undefined,
        onResetChannel: () => undefined,
        onBeforeOpenMoreMenu: () => undefined,
        onApplyModel: () => undefined,
        onChangeDetailVisibility: () => undefined,
        onOpenPermissions: () => undefined,
        onOpenJobsTab: () => undefined,
        onOpenSettings: () => undefined,
        onRevokeFrontierGrant: () => undefined,
        onRevokeAuthGrant: () => undefined,
        onClearFocusedTopic: () => undefined,
        onToggleFocusedTopicDone: () => undefined,
        onToggleTopicApprovalPolicy: (tid: string, nextPolicy: 'auto' | 'require_approval') => {
          toggled.push({ id: tid, policy: nextPolicy });
        },
      },
    });

    const toggle = screen.getByRole('switch', { name: 'Require approval' });
    expect(toggle.getAttribute('aria-checked')).toBe('false');
    await fireEvent.click(toggle);
    expect(toggled).toEqual([{ id: 'top-focus-1', policy: 'require_approval' }]);
  });

  it('redirects #chat/events to #events', async () => {
    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [
            { id: 'general', title: '#general' },
            { id: 'events', title: '#events' },
          ],
        })
      )
    );

    const navigated: string[] = [];
    await appStore.refresh();

    render(ChatView, {
      props: {
        sub: 'events',
        ctx: {
          navigate: (h: string) => {
            navigated.push(h);
          },
          signal: new AbortController().signal,
        },
      },
    });

    await waitFor(() => {
      expect(navigated).toContain('#overview/events');
    });
  });
});
