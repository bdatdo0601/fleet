// oxlint-disable landmines/colocated-tests -- test targets src/components/chat/ChatTopbar.svelte
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import { createInitialChatViewState } from '../../lib/chat/chatActions';
import { setupFleetTestServer } from '../../test-server.test-utils';
import ChatTopbar from './ChatTopbar.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  window.location.hash = '';
  localStorage.clear();
});

describe('Chat drawer cards, topbar select, and #events redirect', () => {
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
});
