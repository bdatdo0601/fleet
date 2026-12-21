// oxlint-disable landmines/colocated-tests -- test targets src/views/ChatView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { getStringProp, type JsonObject, readJsonObject, toJsonValue } from '../lib/decode';
import { appStore } from '../lib/stores/app.svelte';
import {
  mockMethodJson,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.modalOpen) {
    appStore.closeModal(false);
  }

  for (const toastItem of appStore.toasts.slice()) {
    appStore.dismissToast(toastItem.id);
  }

  window.location.hash = '';
  localStorage.clear();
});

async function renderChatShell() {
  window.location.hash = '#chat';
  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ModalHost);
  render(ToastContainer);
}

describe('ChatView integration', () => {
  it('loads channel, persists model override, reconciles optimistic sends, and handles retry and remove on failure', async () => {
    const initialMessages = [
      {
        id: 10,
        role: 'assistant',
        content: 'Ready to help.',
        channel_id: 'general',
        topic_id: 'top-1',
        model: 'google/gemini-4-neon',
        created_at: new Date().toISOString(),
      },
    ];

    const initialTopics = [
      {
        id: 'top-1',
        channel_id: 'general',
        slug: 'setup',
        title: 'Initial Setup',
        status: 'ongoing',
        attention_state: 'open',
        updated_at: new Date().toISOString(),
      },
    ];

    let serverMessages = initialMessages;

    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [
            { id: 'general', title: 'General', model: 'google/gemini-4-neon' },
            { id: 'work', title: 'Work' },
          ],
        })
      ),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: {
            configured: true,
            sandbox: { enabled: true },
            location: { precision: 'coarse' },
          },
        })
      ),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({
          messages: serverMessages,
          topics: initialTopics,
          has_more: false,
        })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: initialTopics }))
    );

    await renderChatShell();

    await screen.findByText('Ready to help.');
    const channelSelect = screen.getByRole('combobox', { name: 'Channel' });
    expect(channelSelect instanceof HTMLSelectElement ? channelSelect.value : '').toBe('general');

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    const modelSelect = screen.getByRole('combobox', { name: 'Model override' });
    await fireEvent.change(modelSelect, { target: { value: 'anthropic/claude-sonnet-5.5' } });

    expect(localStorage.getItem('fleet_chat_model:general')).toBe('anthropic/claude-sonnet-5.5');
    await screen.findByText('Model: claude-sonnet-5.5 ×');

    let releaseSend: (() => void) | undefined;

    const sendGate = new Promise<void>((resolve) => {
      releaseSend = resolve;
    });

    testServer.use(
      http.post('/v1/assistant/messages', async () => {
        await sendGate;

        return HttpResponse.json({
          message: {
            id: 11,
            role: 'user',
            channel_id: 'general',
            content: 'Deploy release v2',
            created_at: new Date().toISOString(),
          },
        });
      })
    );

    const composerInput = screen.getByPlaceholderText('Message assistant…');
    await fireEvent.input(composerInput, { target: { value: 'Deploy release v2' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Send message' }));

    await screen.findByRole('button', { name: 'Sending…' });
    await screen.findByText('Deploy release v2');
    expect(screen.getAllByText('Deploy release v2')).toHaveLength(1);

    const userBubble = document.querySelector('[data-role="user"]');
    expect(userBubble instanceof HTMLElement).toBe(true);
    expect(userBubble?.classList.contains('self-end')).toBe(true);
    expect(userBubble?.parentElement?.classList.contains('flex')).toBe(true);
    expect(userBubble?.parentElement?.classList.contains('flex-col')).toBe(true);

    releaseSend?.();

    await waitFor(() => {
      expect(screen.queryByText('Sending…')).toBeNull();
    });
    expect(screen.getAllByText('Deploy release v2')).toHaveLength(1);

    serverMessages = [
      ...initialMessages,
      {
        id: 11,
        role: 'user',
        channel_id: 'general',
        topic_id: '',
        content: 'Deploy release v2',
        model: 'anthropic/claude-sonnet-5.5',
        created_at: new Date().toISOString(),
      },
    ];

    appStore.dispatchSSE('messages.invalidate', { channel_id: 'general' });

    await waitFor(() => {
      expect(screen.getAllByText('Deploy release v2')).toHaveLength(1);
    });

    testServer.use(
      http.post('/v1/assistant/messages', () =>
        HttpResponse.json({ error: 'Upstream timeout' }, { status: 500 })
      )
    );

    await fireEvent.input(composerInput, { target: { value: 'Check cluster status' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Send message' }));

    await screen.findByText('Failed: Upstream timeout');
    const retryBtn = screen.getByRole('button', { name: 'Retry' });

    const retryPostPromise = mockPostJson('/v1/assistant/messages', {
      message: {
        id: 12,
        role: 'user',
        channel_id: 'general',
        content: 'Check cluster status',
        created_at: new Date().toISOString(),
      },
    });

    await fireEvent.click(retryBtn);
    const retryPayload = await retryPostPromise;
    expect(retryPayload.content).toBe('Check cluster status');
    expect(retryPayload.model).toBe('anthropic/claude-sonnet-5.5');

    await waitFor(() => {
      expect(screen.queryByText('Failed: Upstream timeout')).toBeNull();
    });
    expect(screen.getAllByText('Check cluster status')).toHaveLength(1);

    testServer.use(
      http.post('/v1/assistant/messages', () =>
        HttpResponse.json({ error: 'Network down' }, { status: 500 })
      )
    );

    await fireEvent.input(composerInput, { target: { value: 'Temporary failed note' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Send message' }));

    await screen.findByText('Failed: Network down');
    await fireEvent.click(screen.getByRole('button', { name: 'Remove' }));

    await waitFor(() => {
      expect(screen.queryByText('Temporary failed note')).toBeNull();
    });
    expect(screen.queryByText('Failed: Network down')).toBeNull();
  });

  it('handles host_exec approval cards including 409 conflict auto-dismiss and live SSE streaming', async () => {
    let pendingApprovals = [
      {
        id: 'apr-1',
        channel_id: 'general',
        tool_name: 'host_exec',
        risk_level: 'host_exec',
        summary: 'Run git status on host',
        args_json: JSON.stringify({
          argv: ['git', 'status'],
          mount: 'fleet',
          purpose: 'inspect repo',
        }),
        status: 'pending',
      },
      {
        id: 'apr-2',
        channel_id: 'general',
        tool_name: 'host_exec',
        risk_level: 'host_exec',
        summary: 'Check brew services',
        args_json: JSON.stringify({
          argv: ['brew', 'services', 'list'],
          mount: 'host',
          purpose: 'check daemons',
        }),
        status: 'pending',
      },
    ];

    let streamMessages: Array<{
      id: number;
      role: string;
      content: string;
      model: string;
      created_at: string;
      widgets: Array<{
        kind: string;
        data: {
          steps: Array<{ call_id: string; name: string; summary: string; status: string }>;
          tool_calls: number;
          reasoning: string;
        };
      }>;
    }> = [];

    let messagesLoadCount = 0;

    testServer.use(
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({ config: { configured: true, sandbox: { enabled: false } } })
      ),
      http.get('/v1/assistant/approvals', () => HttpResponse.json({ approvals: pendingApprovals })),
      http.get('/v1/assistant/messages', () => {
        messagesLoadCount += 1;

        return HttpResponse.json({ messages: streamMessages, topics: [], has_more: false });
      })
    );

    await renderChatShell();

    await screen.findByText('Run git status on host');
    await screen.findByText('Check brew services');
    const initialLoadCount = messagesLoadCount;

    pendingApprovals = [pendingApprovals[1]];
    const decideApprovePromise = mockPostJson('/v1/assistant/approvals/apr-1/decide', { ok: true });

    const approveButtons = screen.getAllByRole('button', { name: 'Approve once' });
    await fireEvent.click(approveButtons[0]);

    const approveReq = await decideApprovePromise;
    expect(approveReq).toEqual({ decision: 'approve', scope: 'once' });

    await waitFor(() => {
      expect(screen.queryByText('Run git status on host')).toBeNull();
      expect(messagesLoadCount).toBeGreaterThan(initialLoadCount);
    });

    const afterFirstCount = messagesLoadCount;
    pendingApprovals = [];

    const conflictPromise = mockPostJson(
      '/v1/assistant/approvals/apr-2/decide',
      { error: 'already decided' },
      409
    );

    await fireEvent.click(screen.getByRole('button', { name: 'Approve once' }));
    await conflictPromise;

    await screen.findByText('Approval already decided');

    await waitFor(() => {
      expect(screen.queryByText('Check brew services')).toBeNull();
      expect(messagesLoadCount).toBeGreaterThan(afterFirstCount);
    });

    appStore.dispatchSSE('run.started', {
      run_id: 'ev-1',
      channel_id: 'general',
      topic_id: '',
      data: {
        run_id: 'ev-1',
        model: 'anthropic/claude-sonnet-5.5',
        phase: 'thinking',
        started_at: new Date().toISOString(),
      },
    });

    const thinkingHeadlines = await screen.findAllByText('Thinking (claude-sonnet-5.5)');
    expect(thinkingHeadlines.length).toBeGreaterThan(0);

    appStore.dispatchSSE('run.tool', {
      run_id: 'ev-1',
      channel_id: 'general',
      topic_id: '',
      data: {
        state: 'start',
        call_id: 'call-1',
        name: 'vault_search',
        summary: 'query="deploy"',
        args_preview: '{"query":"deploy"}',
        round: 1,
        tool_calls: 1,
      },
    });

    const toolHeadlines = await screen.findAllByText(/Calling vault_search\(query="deploy"\)/);
    expect(toolHeadlines.length).toBeGreaterThan(0);
    await screen.findByText('vault_search');

    appStore.dispatchSSE('run.delta', {
      run_id: 'ev-1',
      channel_id: 'general',
      topic_id: '',
      data: { kind: 'reasoning', delta: 'Checking deployment runbook first.' },
    });
    await screen.findByText('Checking deployment runbook first.');

    appStore.dispatchSSE('run.delta', {
      run_id: 'ev-1',
      channel_id: 'general',
      topic_id: '',
      data: { kind: 'text', delta: 'Here is the deployment plan.' },
    });
    await screen.findByText('Here is the deployment plan.');

    const finalAssistantMsg = {
      id: 20,
      role: 'assistant',
      content: 'Final deployment plan ready.',
      model: 'anthropic/claude-sonnet-5.5',
      created_at: new Date().toISOString(),
      widgets: [
        {
          kind: 'tool_steps',
          data: {
            steps: [
              { call_id: 'call-1', name: 'vault_search', summary: 'query="deploy"', status: 'ok' },
            ],
            tool_calls: 1,
            reasoning: 'Checking deployment runbook first.',
          },
        },
      ],
    };

    streamMessages = [finalAssistantMsg];

    appStore.dispatchSSE('run.ended', {
      run_id: 'ev-1',
      channel_id: 'general',
      topic_id: '',
      data: { status: 'completed', message: finalAssistantMsg },
    });

    await screen.findByText('Final deployment plan ready.');
    await waitFor(() => {
      expect(screen.queryByText('Here is the deployment plan.')).toBeNull();
    });
  });

  it('supports Topics drawer filtering and creation, Sessions drawer live progress and quick spawn, and Schedules drawer with ScheduleEditorModal', async () => {
    let topicsList = [
      {
        id: 'top-alpha',
        channel_id: 'general',
        slug: 'alpha-deploy',
        title: 'Alpha Deploy',
        status: 'ongoing',
        attention_state: 'open',
        updated_at: new Date().toISOString(),
      },
      {
        id: 'top-beta',
        channel_id: 'general',
        slug: 'beta-billing',
        title: 'Beta Billing',
        status: 'ongoing',
        attention_state: 'needs_user',
        updated_at: new Date().toISOString(),
      },
    ];

    let sessionsList = [
      {
        session_id: 'sess-1',
        device: 'macbook',
        harness: 'claude',
        backend: 'rex',
        name: 'build-fix',
        repo: 'fleet',
        state: 'working',
        live: true,
        summary: 'Running initial tests',
      },
    ];

    let timersList = [
      {
        id: 'tmr-1',
        name: 'daily-standup',
        prompt: 'Summarize overnight alerts',
        channel_id: 'general',
        schedule_kind: 'cron',
        cron_expr: '0 9 * * *',
        enabled: true,
        next_run_at: new Date(Date.now() + 3_600_000).toISOString(),
      },
    ];

    let watchesList = [
      {
        id: 'w-abc123',
        channel_id: 'work',
        target_name: 'demo-agent',
        target_session: 'laptop:claude:1',
        events: ['idle', 'waiting_permission'],
      },
    ];

    testServer.use(
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({ config: { configured: true, sandbox: { enabled: false } } })
      ),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({ messages: [], topics: topicsList, has_more: false })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: topicsList })),
      http.get('/v1/sessions', () => HttpResponse.json({ sessions: sessionsList })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [{ name: 'macbook', ip: '100.64.0.10', kind: 'admin' }],
        })
      ),
      http.get('/v1/providers', () =>
        HttpResponse.json({
          config: {
            default_devices: ['macbook'],
            default_policy: 'auto',
            default_strategy: 'least_agents',
          },
          nodes: [{ device: 'macbook', online: true, live_sessions: 1 }],
        })
      ),
      http.get('/v1/agents/paths', () =>
        HttpResponse.json({
          paths: [
            {
              device: 'macbook',
              path: '/Users/datdo/workspace/fleet',
              tilde_path: '~/workspace/fleet',
              repo: 'fleet',
            },
          ],
          repos: ['fleet'],
          workspaces: {},
        })
      ),
      http.get('/v1/assistant/schedules', () =>
        HttpResponse.json({
          timers: timersList,
          watches: watchesList,
          builtin: [],
        })
      )
    );

    await renderChatShell();
    await screen.findByText(/Short-term thread in #general is empty/);

    await fireEvent.click(screen.getByRole('button', { name: 'Live Briefing drawer' }));
    expect(screen.getByRole('tab', { name: /Briefing/i })).toBeTruthy();
    expect(screen.getByRole('tab', { name: /Topics/i })).toBeTruthy();
    expect(screen.getByRole('tab', { name: /Sessions/i })).toBeTruthy();
    expect(screen.queryByRole('tab', { name: /Jobs/i })).toBeNull();

    await fireEvent.click(screen.getByRole('tab', { name: /Topics/i }));
    await screen.findByText('Alpha Deploy');
    await screen.findByText('Beta Billing');

    const resizeSep = screen.getByRole('button', { name: 'Resize drawer' });
    await fireEvent.keyDown(resizeSep, { key: 'ArrowLeft' });
    expect(localStorage.getItem('fleet_chat_drawer_width')).toBe('380');
    await fireEvent.keyDown(resizeSep, { key: 'ArrowRight' });
    expect(localStorage.getItem('fleet_chat_drawer_width')).toBe('360');
    resizeSep.dispatchEvent(
      new MouseEvent('pointerdown', { button: 0, clientX: 500, bubbles: true, cancelable: true })
    );
    window.dispatchEvent(new MouseEvent('pointermove', { clientX: 440 }));
    window.dispatchEvent(new MouseEvent('pointerup'));
    await tick();
    expect(localStorage.getItem('fleet_chat_drawer_width')).toBe('420');
    await fireEvent.keyDown(resizeSep, { key: 'Home' });
    expect(localStorage.getItem('fleet_chat_drawer_width')).toBe('360');

    const topicSearch = screen.getByRole('searchbox', { name: 'Filter topics' });
    await fireEvent.input(topicSearch, { target: { value: 'Billing' } });
    expect(screen.getByText('Beta Billing')).toBeTruthy();
    expect(screen.queryByText('Alpha Deploy')).toBeNull();

    await fireEvent.input(topicSearch, { target: { value: '' } });

    const createdTopic = {
      id: 'top-gamma',
      channel_id: 'general',
      slug: 'tls-renewal',
      title: 'TLS Renewal',
      status: 'ongoing',
      attention_state: 'open',
      updated_at: new Date().toISOString(),
    };

    topicsList = [...topicsList, createdTopic];
    const createTopicPromise = mockPostJson('/v1/assistant/topics', { topic: createdTopic });

    await fireEvent.click(screen.getByTitle('Create a new topic in this channel'));
    await fireEvent.input(screen.getByPlaceholderText('e.g. TLS cert renewal'), {
      target: { value: 'TLS Renewal' },
    });
    await fireEvent.click(screen.getByRole('button', { name: /Create & Focus/i }));

    const createTopicReq = await createTopicPromise;
    expect(createTopicReq).toEqual({ channel: 'general', title: 'TLS Renewal' });
    await waitFor(() => {
      expect(screen.getAllByText('TLS Renewal').length).toBeGreaterThan(0);
    });

    await fireEvent.click(screen.getByRole('tab', { name: /Sessions/i }));
    await screen.findByText('build-fix');
    await screen.findByText('Running initial tests');

    appStore.dispatchSSE('session_progress', {
      data: {
        session_id: 'sess-1',
        device: 'macbook',
        harness: 'claude',
        backend: 'rex',
        name: 'build-fix',
        repo: 'fleet',
        state: 'waiting_permission',
        live: true,
        summary: 'Waiting to run make check',
      },
    });

    await screen.findByText('Waiting to run make check');

    const sessCard = document.querySelector('article[data-session-id="sess-1"]');
    expect(sessCard?.classList.contains('overflow-hidden')).toBe(true);

    await fireEvent.click(screen.getByTitle('Spawn a Fleet agent session'));
    const spawnDialog = await screen.findByRole('dialog', { name: 'Spawn Agent Session' });

    const quickPromptEl = await within(spawnDialog).findByLabelText('Initial Prompt (optional)');
    await fireEvent.input(quickPromptEl, {
      target: { value: 'Audit CI flake' },
    });

    const plainQuickEnter = new KeyboardEvent('keydown', {
      key: 'Enter',
      bubbles: true,
      cancelable: true,
    });

    quickPromptEl.dispatchEvent(plainQuickEnter);
    expect(plainQuickEnter.defaultPrevented).toBe(false);

    const spawnedSession = {
      session_id: 'sess-2',
      device: 'macbook',
      harness: 'claude',
      backend: 'rex',
      name: 'ci-audit',
      repo: 'fleet',
      state: 'working',
      live: true,
      summary: 'Auditing CI flake',
    };

    sessionsList = [spawnedSession, ...sessionsList];

    const spawnPromise = mockPostJson('/v1/sessions/spawn', {
      harness: 'claude',
      backend: 'rex',
      session_name: 'ci-audit',
      target_device: 'macbook',
      session: spawnedSession,
    });

    await fireEvent.keyDown(quickPromptEl, { key: 'Enter', shiftKey: true });
    const spawnReq = await spawnPromise;
    expect(spawnReq.prompt).toBe('Audit CI flake');
    expect(spawnReq.harness).toBe('claude');
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: 'Spawn Agent Session' })).toBeNull()
    );
    await screen.findByText('ci-audit');

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Scheduled Jobs/ }));
    await screen.findByText('daily-standup');

    const scheduleFilters = screen.getByRole('group', { name: 'Filter schedules by kind' });
    const scheduleAllBtn = within(scheduleFilters).getByRole('button', { name: /^All/ });
    expect(scheduleAllBtn.classList.contains('rounded-full')).toBe(true);
    expect(scheduleAllBtn.classList.contains('border')).toBe(true);

    const patchTimerPromise = mockMethodJson('patch', '/v1/assistant/timers/tmr-1', { ok: true });
    await fireEvent.click(screen.getByRole('button', { name: 'Edit' }));
    await screen.findByText('Edit Timer · daily-standup');

    await fireEvent.input(screen.getByLabelText('Task Prompt'), {
      target: { value: 'Summarize alerts and open PRs' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }));

    const patchTimerReq = await patchTimerPromise;
    expect(patchTimerReq.prompt).toBe('Summarize alerts and open PRs');
    await screen.findByText('Updated timer "daily-standup"');

    const newTimer = {
      id: 'tmr-2',
      name: 'weekly-brag',
      prompt: 'Summarize shipped PRs',
      channel_id: 'general',
      schedule_kind: 'cron',
      cron_expr: '0 16 * * 5',
      enabled: true,
      next_run_at: new Date(Date.now() + 7_200_000).toISOString(),
    };

    timersList = [...timersList, newTimer];
    const createTimerPromise = mockPostJson('/v1/assistant/timers', { timer: newTimer });

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Scheduled Jobs/ }));
    await fireEvent.click(await screen.findByTitle('Create a new scheduled timer'));

    await screen.findByText('New Scheduled Timer');
    await fireEvent.input(screen.getByPlaceholderText('e.g. weekly-brag'), {
      target: { value: 'weekly-brag' },
    });
    await fireEvent.input(
      screen.getByPlaceholderText('Instructions for the assistant when this job fires...'),
      { target: { value: 'Summarize shipped PRs' } }
    );
    await fireEvent.click(screen.getByRole('button', { name: 'Create Timer' }));

    const createTimerReq = await createTimerPromise;
    expect(createTimerReq.name).toBe('weekly-brag');
    expect(createTimerReq.prompt).toBe('Summarize shipped PRs');
    expect(createTimerReq.channel_id).toBe('general');
    expect(createTimerReq.schedule_kind).toBe('cron');
    await screen.findByText('Scheduled timer "weekly-brag"');

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Scheduled Jobs/ }));
    const watchTitle = await screen.findByText('Watch: demo-agent');
    const watchCard = watchTitle.closest('article');
    expect(watchCard).toBeTruthy();

    if (!watchCard) {
      throw new Error('Expected watch card article');
    }

    watchesList = [];

    const deleteWatchPromise = mockMethodJson('delete', '/v1/assistant/watches/w-abc123', {
      ok: true,
      deleted: 1,
    });

    await fireEvent.click(within(watchCard).getByRole('button', { name: 'Delete' }));
    const confirmDialog = await screen.findByRole('dialog', { name: 'Delete Watch' });
    const confirmBtns = within(confirmDialog).getAllByRole('button', { name: 'Delete' });
    await fireEvent.click(confirmBtns[confirmBtns.length - 1]);

    await deleteWatchPromise;
    await screen.findByText('Deleted "Watch: demo-agent"');
    await waitFor(() => {
      expect(screen.queryByText('Watch: demo-agent')).toBeNull();
    });
  });

  it('operates ChatSettingsModal, ChatPermissionsModal, ChatWorkspaceModal, and ChatLocationModal', async () => {
    let configPosts = 0;
    let statusLoadCount = 0;

    testServer.use(
      http.get('/v1/assistant/status', () => {
        statusLoadCount += 1;

        return HttpResponse.json({
          config: {
            configured: true,
            sandbox: { enabled: true },
            location: { precision: 'coarse' },
          },
        });
      }),
      http.get('/v1/assistant/config', () =>
        HttpResponse.json({
          config: {
            enabled: true,
            zdr: false,
            auto_approve: false,
            vault_path: '/Users/datdo/vault',
            effective_vault_path: '/Users/datdo/vault',
            models: { default_chat: 'google/gemini-4-neon' },
            routing: { mode: 'hybrid' },
            mcp_servers: [],
            sandbox: { enabled: true, code_mode: 'code_only' },
            host_access: { enabled: true, paths: [] },
          },
        })
      ),
      http.get('/v1/assistant/mcp', () => HttpResponse.json({ servers: [], statuses: [] })),
      http.get('/v1/assistant/timers', () => HttpResponse.json({ timers: [] })),
      http.post('/v1/assistant/config', () => {
        configPosts += 1;

        return HttpResponse.json({ ok: true });
      }),
      http.get('/v1/assistant/permissions', () =>
        HttpResponse.json({
          assistant_user: 'fleet-assistant',
          untrusted_allow_network: false,
          observed_events: [
            {
              source: 'plugin:slacker',
              type: 'slack.message',
              sample_actor: 'alice',
              sample_title: 'Deploy alert',
              count: 3,
              trusted: false,
            },
          ],
          owner_policy: { event_trust: [] },
          path_statuses: [{ path: '/Users/datdo/Notes', mode: 'read_only', reason: 'Vault' }],
          active_grants: [],
        })
      ),
      http.get('/v1/assistant/sandbox/files', () =>
        HttpResponse.json({
          in: [{ path: 'in/spec.md', size_bytes: 512, source: 'upload' }],
          out: [{ path: 'out/report.txt', size_bytes: 1024, source: 'sandbox' }],
          root: [],
          retention_days: 7,
          total_bytes: 1536,
        })
      ),
      http.get('/v1/assistant/sandbox/file', () => HttpResponse.text('Quarterly report summary'))
    );

    await renderChatShell();
    await screen.findByText(/Short-term thread in #general is empty/);
    expect(statusLoadCount).toBe(1);

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Assistant Settings' }));
    await screen.findByText('Core Assistant');

    await fireEvent.click(screen.getByRole('tab', { name: 'Integrations' }));
    const mcpField = screen.getByLabelText('External stdio / HTTP MCP Servers (JSON)');
    await fireEvent.input(mcpField, { target: { value: '{bad json' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }));

    await screen.findByText('Invalid MCP servers JSON');
    expect(configPosts).toBe(0);

    const saveConfigPromise = mockPostJson('/v1/assistant/config', { ok: true });
    await fireEvent.input(mcpField, {
      target: { value: '[{"name":"linear","transport":"stdio","enabled":true}]' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }));

    const savedCfgReq = await saveConfigPromise;
    expect(savedCfgReq.mcp_servers).toEqual([
      { name: 'linear', transport: 'stdio', enabled: true },
    ]);
    await screen.findByText('Assistant configuration saved');

    await waitFor(() => {
      expect(statusLoadCount).toBeGreaterThanOrEqual(2);
    });

    const statusCountAfterSettings = statusLoadCount;

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Permissions & Trust/i }));
    await screen.findByText('Event Trust Scanner');
    await screen.findByText('plugin:slacker · slack.message');

    const trustPutPromise = mockMethodJson('put', '/v1/assistant/permissions/event-trust', {
      ok: true,
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Mark Trusted' }));

    const trustReq = await trustPutPromise;
    expect(trustReq).toEqual({
      source: 'plugin:slacker',
      type: 'slack.message',
      actor: 'alice',
      trust: 'trusted',
      note: 'web permissions toggle',
    });
    await screen.findByText('Event trust rule saved');
    await fireEvent.click(screen.getByRole('button', { name: 'Done' }));

    await waitFor(() => {
      expect(statusLoadCount).toBeGreaterThan(statusCountAfterSettings);
    });

    await screen.findByText(/Short-term thread in #general is empty/);

    expect(screen.queryByRole('button', { name: 'Scheduled Jobs' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Sandbox Work Files' })).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Work Files/ }));
    await screen.findByText('report.txt');
    await screen.findByText('spec.md');

    const previewButtons = screen.getAllByRole('button', { name: 'Preview' });
    await fireEvent.click(previewButtons[0]);
    await screen.findByText('Quarterly report summary');

    const deleteFilePromise = mockMethodJson('delete', '/v1/assistant/sandbox/file', { ok: true });
    await fireEvent.click(screen.getByRole('button', { name: 'Delete out/report.txt' }));
    await deleteFilePromise;
    await fireEvent.click(screen.getByRole('button', { name: 'Close modal' }));

    await fireEvent.click(screen.getByRole('button', { name: 'Location sharing' }));
    await screen.findByText('Share Approximate Location?');

    const locationPostPromise = mockPostJson('/v1/assistant/location', {
      resolved: {
        available: true,
        status: 'live',
        precision: 'coarse',
        timezone: 'America/Los_Angeles',
        location: {
          label: 'San Francisco, CA',
          lat: 37.77,
          lng: -122.42,
          precision: 'coarse',
          source: 'web_manual',
        },
      },
    });

    await fireEvent.input(screen.getByPlaceholderText('e.g. Boston, MA'), {
      target: { value: 'San Francisco, CA' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Set City Manually' }));

    const locationReq = await locationPostPromise;
    expect(locationReq.label).toBe('San Francisco, CA');
    expect(locationReq.source).toBe('web_manual');
    await screen.findByText('Location set: San Francisco, CA');
    await screen.findByText('San Francisco');
  });

  it('keeps scroll position stable when scrolled up during tool_start/tool_done/delta SSE updates and re-engages via Jump to latest', async () => {
    const serverMsgs = [
      {
        id: 501,
        role: 'assistant',
        content: 'Initial response in #general.',
        channel_id: 'general',
        topic_id: 'top-scroll',
        model: 'google/gemini-4-neon',
        created_at: new Date().toISOString(),
      },
    ];

    const topics = [
      {
        id: 'top-scroll',
        channel_id: 'general',
        slug: 'scroll-check',
        title: 'Scroll Check',
        status: 'ongoing',
        attention_state: 'open',
        updated_at: new Date().toISOString(),
      },
    ];

    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [{ id: 'general', title: 'General', model: 'google/gemini-4-neon' }],
        })
      ),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: { configured: true, sandbox: { enabled: false } },
        })
      ),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({ messages: serverMsgs, topics, has_more: false })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics }))
    );

    await renderChatShell();
    await screen.findByText('Initial response in #general.');

    const scrollEl = document.querySelector('[data-chat-message-list]');
    expect(scrollEl instanceof HTMLElement).toBe(true);

    if (!(scrollEl instanceof HTMLElement)) {
      throw new Error('Missing chat message list scroll container');
    }

    let mockScrollHeight = 1600;
    let mockScrollTop = 1600;

    Object.defineProperty(scrollEl, 'scrollHeight', {
      configurable: true,
      get: () => mockScrollHeight,
    });
    Object.defineProperty(scrollEl, 'clientHeight', {
      configurable: true,
      value: 400,
    });
    Object.defineProperty(scrollEl, 'scrollTop', {
      configurable: true,
      get: () => mockScrollTop,
      set: (val: number) => {
        mockScrollTop = val;
      },
    });
    Object.defineProperty(scrollEl, 'scrollTo', {
      configurable: true,
      value: (opts: ScrollToOptions) => {
        mockScrollTop = opts.top ?? mockScrollTop;
      },
    });

    const emitSSE = (type: string, data: JsonObject) => {
      window.dispatchEvent(
        new CustomEvent('fleet-sse', {
          detail: {
            type,
            payload: {
              run_id: 'ev-scroll',
              channel_id: 'general',
              topic_id: 'top-scroll',
              data,
            },
          },
        })
      );
    };

    emitSSE('run.started', { run_id: 'ev-scroll', model: 'google/gemini-4-neon' });
    await waitFor(() => {
      expect(mockScrollTop).toBe(1600);
    });

    mockScrollTop = 600;
    await fireEvent.wheel(scrollEl, { deltaY: -120 });
    await fireEvent.scroll(scrollEl);

    const jumpBtn = await screen.findByRole('button', { name: 'Jump to latest' });
    expect(mockScrollTop).toBe(600);

    mockScrollHeight = 1750;
    emitSSE('run.tool', {
      state: 'start',
      step_id: 'call_1',
      name: 'shell_exec',
      args_summary: 'make test',
    });
    mockScrollHeight = 1850;
    emitSSE('run.tool', {
      state: 'done',
      step_id: 'call_1',
      name: 'shell_exec',
      duration_ms: 140,
      tool_calls: 1,
    });
    emitSSE('run.delta', { kind: 'reasoning', delta: 'Checking build output' });
    emitSSE('run.delta', { kind: 'text', delta: 'Working on it' });
    emitSSE('message.updated', { id: 501 });

    await screen.findByText('Working on it');
    await tick();

    expect(mockScrollTop).toBe(600);
    expect(screen.getByRole('button', { name: 'Jump to latest' })).toBeTruthy();

    await fireEvent.click(jumpBtn);
    expect(mockScrollTop).toBe(1850);
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: 'Jump to latest' })).toBeNull();
    });

    mockScrollHeight = 2050;
    emitSSE('run.tool', {
      state: 'start',
      step_id: 'call_2',
      name: 'read_file',
      args_summary: 'web/src/App.svelte',
    });
    await waitFor(() => {
      expect(mockScrollTop).toBe(2050);
    });
  });

  it('supports Select mode cross-channel batch merge, Tidy button, MoveTopicModal cross-channel choices, and builtin:topic_lifecycle Run now', async () => {
    const crossTopics = [
      {
        id: 'top-gen-1',
        channel_id: 'general',
        slug: 'gen-alert',
        title: 'General Alert',
        status: 'ongoing',
        attention_state: 'open',
        updated_at: new Date().toISOString(),
      },
      {
        id: 'top-work-1',
        channel_id: 'work',
        slug: 'work-alert',
        title: 'Work Alert',
        status: 'ongoing',
        attention_state: 'needs_user',
        updated_at: new Date(Date.now() - 60_000).toISOString(),
      },
    ];

    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [
            { id: 'general', title: 'General', model: 'google/gemini-4-neon' },
            { id: 'work', title: 'Work' },
          ],
        })
      ),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: { configured: true, sandbox: { enabled: true } },
        })
      ),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({
          channel: 'general',
          messages: [
            {
              id: 701,
              role: 'user',
              content: 'Alert message to move',
              channel_id: 'general',
              topic_id: 'top-gen-1',
              created_at: new Date().toISOString(),
            },
          ],
          topics: [crossTopics[0]],
          has_more: false,
        })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: crossTopics })),
      http.get('/v1/assistant/schedules', () =>
        HttpResponse.json({
          timers: [],
          watches: [],
          builtin: [
            {
              id: 'builtin:topic_lifecycle',
              kind: 'topic_lifecycle',
              name: 'Topic Lifecycle',
              description: 'Reconciles and tidies topics',
              schedule_label: 'Every 2m',
              interval_seconds: 120,
              channel_id: 'general',
              enabled: true,
              last_run_at: new Date().toISOString(),
              next_run_at: new Date(Date.now() + 120_000).toISOString(),
              settings_tab: 'general',
            },
          ],
        })
      )
    );

    await renderChatShell();
    await screen.findByText('Alert message to move');

    await fireEvent.click(screen.getByTitle(/General Alert \(\$gen-alert\)/));
    await fireEvent.click(screen.getByRole('button', { name: 'Move to another topic…' }));
    await screen.findByText('Move Message to Topic');
    expect(screen.getByRole('option', { name: /\[#work\] Work Alert/ })).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));

    await fireEvent.click(screen.getByRole('button', { name: 'Live Briefing drawer' }));
    await fireEvent.click(screen.getByRole('tab', { name: /Topics/i }));
    await screen.findAllByText('General Alert');
    await screen.findByText('Work Alert');

    await fireEvent.click(screen.getByRole('button', { name: 'Topic list actions' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Select topics' }));
    await fireEvent.click(screen.getByRole('checkbox', { name: 'Select General Alert' }));
    await fireEvent.click(screen.getByRole('checkbox', { name: 'Select Work Alert' }));

    const mergePromise = mockPostJson('/v1/assistant/topics/merge', {
      topic: { ...crossTopics[0], title: 'Unified Alerts' },
      merged_count: 1,
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Merge (2)' }));

    const mergePanel = screen.getByText('Merge 2 topics into:').parentElement;
    expect(mergePanel).toBeTruthy();

    if (!mergePanel) {
      throw new Error('missing merge panel');
    }

    await fireEvent.click(within(mergePanel).getByRole('button', { name: /General Alert/ }));
    await fireEvent.input(screen.getByLabelText('Merged topic title'), {
      target: { value: 'Unified Alerts' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Confirm Merge' }));

    const mergeReq = await mergePromise;
    expect(mergeReq.target_topic_id).toBe('top-gen-1');
    expect(mergeReq.source_topic_ids).toEqual(['top-work-1']);
    expect(mergeReq.title).toBe('Unified Alerts');

    const tidyPromise = mockPostJson('/v1/assistant/topics/tidy', {
      ok: true,
      report: {
        trigger: 'manual',
        reconciled: 1,
        orphans_pruned: 0,
        archived: 1,
        decayed: 0,
        merged: 1,
        ran_at: new Date().toISOString(),
      },
    });

    await fireEvent.click(await screen.findByRole('button', { name: 'Topic list actions' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Tidy topics' }));
    await tidyPromise;

    await fireEvent.click(screen.getByRole('button', { name: 'More chat options' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Scheduled Jobs/ }));
    await screen.findByText('Topic Lifecycle');

    const runNowPromise = mockPostJson('/v1/assistant/topics/tidy', {
      ok: true,
      report: {
        trigger: 'manual',
        reconciled: 0,
        orphans_pruned: 0,
        archived: 0,
        decayed: 0,
        merged: 0,
        ran_at: new Date().toISOString(),
      },
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Run now' }));
    await runNowPromise;
  });

  it('silently refreshes chat channel without showing loading state or recreating message bubbles', async () => {
    let statusLoads = 0;

    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [{ id: 'general', title: 'General', model: 'google/gemini-4-neon' }],
        })
      ),
      http.get('/v1/assistant/status', () => {
        statusLoads += 1;

        return HttpResponse.json({
          config: { configured: true, sandbox: { enabled: false } },
        });
      }),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({
          messages: [
            {
              id: 77,
              role: 'assistant',
              content: 'Keep bubble stable',
              channel_id: 'general',
              created_at: new Date().toISOString(),
            },
          ],
          topics: [],
          has_more: false,
        })
      )
    );

    await renderChatShell();
    const bubbleBefore = (await screen.findByText('Keep bubble stable')).closest('[data-role]');
    expect(bubbleBefore).toBeTruthy();

    const prevStatusLoads = statusLoads;
    await appStore.refresh({ background: true });
    await waitFor(() => {
      expect(statusLoads).toBeGreaterThan(prevStatusLoads);
    });
    await tick();

    expect(screen.queryByText(/Loading #general/)).toBeNull();
    expect(screen.getByText('Keep bubble stable').closest('[data-role]')).toBe(bubbleBefore);
  });

  it('patches message widgets in-place on message_updated SSE and handles 409 conflict on stale widget clicks', async () => {
    let postBody: JsonObject | null = null;
    let returnConflict = false;

    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [{ id: 'general', title: 'General', model: 'google/gemini-4-neon' }],
        })
      ),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: { configured: true, sandbox: { enabled: false } },
        })
      ),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({
          messages: [
            {
              id: 88,
              role: 'assistant',
              channel_id: 'general',
              content: 'Choose deployment target:',
              created_at: new Date().toISOString(),
              widgets: [
                {
                  kind: 'choices',
                  title: 'Deploy',
                  data: {
                    choices: [
                      { label: 'Staging', value: 'deploy staging' },
                      { label: 'Prod', value: 'deploy prod' },
                    ],
                  },
                  action_state: { status: 'open' },
                },
              ],
            },
          ],
          topics: [],
          has_more: false,
        })
      ),
      http.post('/v1/assistant/messages', async ({ request }) => {
        postBody = readJsonObject(toJsonValue(await request.json()));

        if (returnConflict) {
          return HttpResponse.json({ error: 'Action has expired' }, { status: 409 });
        }

        return HttpResponse.json(
          {
            message: {
              id: 89,
              role: 'user',
              channel_id: 'general',
              content: getStringProp(postBody, 'content'),
              created_at: new Date().toISOString(),
            },
          },
          { status: 202 }
        );
      })
    );

    await renderChatShell();
    const stagingBtn = await screen.findByRole('button', { name: 'Staging' });
    expect(stagingBtn).toHaveProperty('disabled', false);

    returnConflict = true;
    await fireEvent.click(stagingBtn);
    await waitFor(() => {
      expect(postBody?.widget_action).toEqual({
        message_id: 88,
        widget_index: 0,
        label: 'Staging',
        choice_index: 0,
      });
    });
    expect(await screen.findByText('Action has expired')).toBeTruthy();

    window.dispatchEvent(
      new CustomEvent('fleet-sse', {
        detail: {
          type: 'message.updated',
          payload: {
            channel_id: 'general',
            data: {
              id: 88,
              widgets: [
                {
                  kind: 'choices',
                  title: 'Deploy',
                  data: {
                    choices: [
                      { label: 'Staging', value: 'deploy staging' },
                      { label: 'Prod', value: 'deploy prod' },
                    ],
                  },
                  action_state: { status: 'expired', reason: 'Action expired' },
                },
              ],
            },
          },
        },
      })
    );

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Staging' })).toHaveProperty('disabled', true);
    });
    expect(screen.getByText('Expired')).toBeTruthy();
  });
});
