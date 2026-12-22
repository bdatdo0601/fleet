// oxlint-disable landmines/colocated-tests -- test targets src/views/AgentsView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
import {
  buildOverviewPayload,
  mockMethodJson,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../test-server.test-utils';
import AgentsView from './AgentsView.svelte';
import MemoryView from './MemoryView.svelte';

setupFleetTestServer();

function resetAppStoreTransientUI() {
  while (appStore.modalOpen) {
    appStore.closeModal();
  }

  for (const toastItem of appStore.toasts) {
    appStore.dismissToast(toastItem.id);
  }
}

function buildSampleSessions() {
  return [
    {
      session_id: 'sess-wait',
      name: 'alpha-approver',
      device: 'macbook',
      harness: 'claude',
      backend: 'rex',
      repo: 'fleet',
      branch: 'main',
      live: true,
      state: 'waiting_permission',
      waiting_seconds: 95,
      summary: 'Waiting to run make check',
      git_diff_stat: 'src/a.ts | 10 +++--\n 1 file changed, 8 insertions(+), 2 deletions(-)',
      external_links: [
        {
          rel: 'web',
          provider: 'github',
          label: 'org/fleet',
          url: 'https://github.com/org/fleet',
        },
      ],
      updated_at: '2026-12-09T04:55:00Z',
      started_at: '2026-12-09T04:40:00Z',
      pending_action: {
        action_id: 'act-1',
        tool: 'bash',
        detail: 'make check',
      },
      effective_capabilities: {
        follow_up_idle: { ok: true, via: 'pty' },
        queue_while_busy: { ok: true, via: 'pty' },
        steer_mid_turn: { ok: false, reason: 'Unsupported in rex mode' },
        remote_approve: { ok: true, via: 'hook' },
      },
    },
    {
      session_id: 'sess-work',
      name: 'beta-builder',
      device: 'studio',
      harness: 'codex',
      backend: 'tmux',
      repo: 'docs',
      branch: 'feat',
      live: true,
      state: 'working',
      summary: 'Refactoring integration tests',
      updated_at: '2026-12-09T04:59:00Z',
      started_at: '2026-12-09T04:50:00Z',
      effective_capabilities: {
        follow_up_idle: { ok: true, via: 'tmux' },
      },
    },
    {
      session_id: 'sess-closed',
      name: 'gamma-archived',
      device: 'macbook',
      harness: 'claude',
      backend: 'rex',
      repo: 'fleet',
      live: false,
      state: 'closed',
      summary: 'Completed earlier task',
      updated_at: '2026-12-09T03:00:00Z',
    },
  ];
}

function buildSampleProviders() {
  return {
    config: {
      default_devices: ['macbook'],
      default_strategy: 'least_agents',
      default_policy: 'auto',
      devices: {
        macbook: { workspace_dir: '~/workspace' },
      },
    },
    nodes: [
      {
        device: 'macbook',
        online: true,
        health_status: 'ok',
        default_backend: 'rex',
        live_sessions: 2,
        version: '1.2.3',
        providers: [
          { provider: 'claude', backend: 'rex', available: true },
          { provider: 'codex', backend: 'tmux', available: true },
        ],
      },
    ],
    profiles: [
      {
        provider: 'claude',
        backend: 'rex',
        follow_up_idle: { supported: true, mechanism: 'pty' },
        queue_while_busy: { supported: true, mechanism: 'pty' },
        steer_mid_turn: { supported: false },
        turn_reply_capture: { supported: true, mechanism: 'hook' },
        archive_reconcile: { supported: true, mechanism: 'jsonl' },
      },
    ],
  };
}

function getCardButtonByText(text: string) {
  const el = screen.getByText(text);
  const btn = el.closest('button');

  if (!btn) {
    throw new Error(`Expected button ancestor for ${text}`);
  }

  return btn;
}

function getCardArticleByText(text: string) {
  const el = screen.getByText(text);
  const article = el.closest('article');

  if (!article) {
    throw new Error(`Expected article ancestor for ${text}`);
  }

  return article;
}

afterEach(() => {
  cleanup();
  resetAppStoreTransientUI();
  window.location.hash = '';
  localStorage.clear();
});

describe('AgentsView integration', () => {
  it('renders sessions and nodes, switches Board/List views, filters by state and search, and updates live via SSE', async () => {
    const sessions = buildSampleSessions();
    const providers = buildSampleProviders();

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/sessions', () => HttpResponse.json({ sessions })),
      http.get('/v1/providers', () => HttpResponse.json(providers))
    );

    window.location.hash = '#agents/sessions';
    await appStore.refresh();

    render(AgentsView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('alpha-approver');
    expect(screen.getByText('beta-builder')).toBeTruthy();
    expect(screen.queryByText('gamma-archived')).toBeNull();

    const alphaCard = getCardArticleByText('alpha-approver');
    expect(within(alphaCard).getByText('1 file')).toBeTruthy();
    expect(within(alphaCard).getByText('+8')).toBeTruthy();
    expect(within(alphaCard).getByText('-2')).toBeTruthy();
    expect(within(alphaCard).getByRole('link', { name: /^org\/fleet/ })).toBeTruthy();
    expect(within(alphaCard).getByText('Standalone')).toBeTruthy();

    const approvePromise = mockPostJson('/v1/sessions/sess-wait/respond', {
      decision: 'approve',
      via: 'hook',
    });

    await fireEvent.click(within(alphaCard).getByRole('button', { name: 'Approve' }));
    expect(await approvePromise).toEqual({
      action_id: 'act-1',
      decision: 'approve',
    });

    const listBtn = screen.getByRole('button', { name: 'List' });
    await fireEvent.click(listBtn);

    const table = await screen.findByRole('table');
    expect(within(table).getByText('alpha-approver')).toBeTruthy();
    expect(within(table).getByText('beta-builder')).toBeTruthy();

    const waitingChip = screen.getByRole('button', { name: 'Waiting' });
    await fireEvent.click(waitingChip);
    expect(within(table).getByText('alpha-approver')).toBeTruthy();
    expect(within(table).queryByText('beta-builder')).toBeNull();

    const allChip = screen.getByRole('button', { name: 'All (incl. closed)' });
    await fireEvent.click(allChip);
    expect(within(table).getByText('gamma-archived')).toBeTruthy();

    const searchInput = screen.getByRole('searchbox', { name: 'Search sessions' });
    await fireEvent.input(searchInput, { target: { value: 'beta' } });
    expect(within(table).getByText('beta-builder')).toBeTruthy();
    expect(within(table).queryByText('alpha-approver')).toBeNull();

    await fireEvent.input(searchInput, { target: { value: '' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Live' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Board' }));

    await screen.findByText('Refactoring integration tests');
    appStore.dispatchSSE('session_progress', {
      data: {
        session_id: 'sess-work',
        state: 'working',
        live: true,
        live_progress: {
          phase: 'Running vitest suite',
          steps: [{ title: 'AgentsView test', status: 'done' }],
        },
      },
    });

    await screen.findByText(/Running vitest suite · 1\/1 steps/);

    const nodesTab = screen.getByRole('tab', { name: /Nodes & Providers/i });
    await fireEvent.click(nodesTab);

    await screen.findByText('Provider Capability Matrix');
    expect(screen.getByText('macbook')).toBeTruthy();
    expect(screen.getByText('1.2.3')).toBeTruthy();
    expect(screen.getAllByText('claude:rex').length).toBeGreaterThanOrEqual(2);
  });

  it('opens Inspect modal, displays capability error banner, sends follow-up, and spawns a new session', async () => {
    const sessions = buildSampleSessions();
    const providers = buildSampleProviders();

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/sessions', () => HttpResponse.json({ sessions })),
      http.get('/v1/sessions/sess-wait', () => HttpResponse.json({ session: sessions[0] })),
      http.get('/v1/sessions/sess-wait/artifacts', () => HttpResponse.json({ artifacts: [] })),
      http.get('/v1/providers', () => HttpResponse.json(providers)),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [{ name: 'macbook', kind: 'admin' }],
        })
      ),
      http.get('/v1/agents/paths', () =>
        HttpResponse.json({
          paths: [
            {
              device: 'macbook',
              path: '/Users/dev/workspace/fleet',
              subpath: 'fleet',
              repo: 'fleet',
            },
          ],
          repos: ['fleet'],
          workspaces: { macbook: ['~/workspace'] },
        })
      )
    );

    window.location.hash = '#agents/sessions';
    await appStore.refresh();

    render(AgentsView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('alpha-approver');
    await fireEvent.click(getCardButtonByText('alpha-approver'));

    const inspectDialog = await screen.findByRole('dialog');
    expect(within(inspectDialog).getByText('Session: alpha-approver')).toBeTruthy();

    await fireEvent.click(within(inspectDialog).getByRole('tab', { name: 'Follow-Up' }));

    const modeSelect = within(inspectDialog).getByLabelText(/Delivery mode/i);
    const promptBox = within(inspectDialog).getByLabelText('Follow-Up Prompt');
    const sendBtn = within(inspectDialog).getByRole('button', { name: 'Send Follow-Up' });

    const capErrorPromise = mockPostJson(
      '/v1/sessions/sess-wait/follow-up',
      {
        error: 'capability_unsupported',
        capability: 'steer_mid_turn',
        reason: 'Provider does not support steering mid-turn',
        supported_alternatives: ['queue_next', 'wake_idle'],
      },
      409
    );

    await fireEvent.change(modeSelect, { target: { value: 'steer' } });
    await fireEvent.input(promptBox, { target: { value: 'Focus on failing tests first' } });
    await fireEvent.click(sendBtn);

    expect(await capErrorPromise).toEqual({
      message: 'Focus on failing tests first',
      mode: 'steer',
    });

    await within(inspectDialog).findByText('capability_unsupported');
    expect(within(inspectDialog).getByText(/steer_mid_turn/)).toBeTruthy();
    expect(
      within(inspectDialog).getByText(
        /Provider does not support steering mid-turn · alternatives: queue_next, wake_idle/
      )
    ).toBeTruthy();

    const followUpPromise = mockPostJson('/v1/sessions/sess-wait/follow-up', {
      session_id: 'sess-wait',
      via: 'pty',
      mode: 'queue_next',
    });

    await fireEvent.change(modeSelect, { target: { value: 'queue_next' } });
    await fireEvent.click(sendBtn);

    expect(await followUpPromise).toEqual({
      message: 'Focus on failing tests first',
      mode: 'queue_next',
    });

    await within(inspectDialog).findByText('Delivered to sess-wait via pty (mode=queue_next)');
    await screen.findByText('Follow-up delivered via pty');

    await fireEvent.input(promptBox, { target: { value: 'Line 1' } });

    const plainEnter = new KeyboardEvent('keydown', {
      key: 'Enter',
      bubbles: true,
      cancelable: true,
    });

    promptBox.dispatchEvent(plainEnter);
    expect(plainEnter.defaultPrevented).toBe(false);

    const shiftFollowUpPromise = mockPostJson('/v1/sessions/sess-wait/follow-up', {
      session_id: 'sess-wait',
      via: 'pty',
      mode: 'queue_next',
    });

    await fireEvent.keyDown(promptBox, { key: 'Enter', shiftKey: true });
    expect(await shiftFollowUpPromise).toEqual({
      message: 'Line 1',
      mode: 'queue_next',
    });

    await fireEvent.click(within(inspectDialog).getByRole('button', { name: 'Close modal' }));

    const spawnTrigger = await screen.findByRole('button', { name: '+ Spawn Session' });
    await fireEvent.click(spawnTrigger);

    const spawnDialog = await screen.findByRole('dialog');
    expect(within(spawnDialog).getByText('Spawn Agent Session')).toBeTruthy();

    const spawnPromise = mockPostJson('/v1/sessions/spawn', {
      session_id: 'sess-new',
      session_name: 'delta-worker',
      harness: 'codex',
      backend: 'rex',
      target_device: 'macbook',
    });

    await fireEvent.change(within(spawnDialog).getByLabelText('Provider / Harness'), {
      target: { value: 'codex' },
    });
    await fireEvent.change(within(spawnDialog).getByLabelText('Backend'), {
      target: { value: 'rex' },
    });
    await fireEvent.input(within(spawnDialog).getByLabelText('Session Name (optional)'), {
      target: { value: 'delta-worker' },
    });
    await fireEvent.input(within(spawnDialog).getByLabelText('Directory / Repo'), {
      target: { value: 'fleet' },
    });
    await fireEvent.input(within(spawnDialog).getByLabelText('Initial Prompt (optional)'), {
      target: { value: 'Check build status' },
    });

    await fireEvent.click(within(spawnDialog).getByRole('button', { name: 'Spawn Session' }));

    expect(await spawnPromise).toEqual({
      source: 'ui',
      harness: 'codex',
      backend: 'rex',
      name: 'delta-worker',
      devices: [],
      strategy: '',
      policy: '',
      repo_path: 'fleet',
      prompt: 'Check build status',
    });

    await screen.findByText('Spawned codex:rex session delta-worker on macbook');
  });
});

describe('MemoryView integration', () => {
  it('renders memory entries, filters by scope and search, creates an entry, and edits then archives it', async () => {
    let entries = [
      {
        scope: 'global',
        key: 'coding-style',
        kind: 'preference',
        tier: 'always',
        status: 'active',
        summary: 'Use concise technical prose',
        body: 'Keep responses under 20 words per sentence.',
        source: 'human',
        revision: 1,
        updated_at: '2026-12-09T04:00:00Z',
      },
      {
        scope: 'repo:fleet',
        key: 'test-runner',
        kind: 'project',
        tier: 'searchable',
        status: 'active',
        summary: 'Run vitest in web directory',
        body: 'Use ./node_modules/.bin/vitest run inside web/.',
        source: 'curator',
        revision: 2,
        updated_at: '2026-12-09T04:30:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'repo:fleet'] })),
      http.get('/v1/memory', ({ request }) => {
        const url = new URL(request.url);
        const scope = url.searchParams.get('scope') || '';
        const q = (url.searchParams.get('q') || '').toLowerCase();

        const filtered = entries.filter((item) => {
          if (scope && item.scope !== scope) {
            return false;
          }

          if (!q) {
            return true;
          }

          return `${item.key} ${item.summary} ${item.body}`.toLowerCase().includes(q);
        });

        return HttpResponse.json({ memories: filtered });
      }),
      http.get('/v1/memory/item', () =>
        HttpResponse.json({
          memory: entries[0],
          history: [
            {
              scope: entries[0].scope,
              key: entries[0].key,
              revision: 1,
              status: 'active',
              source: 'human',
              reason: 'initial',
              summary: entries[0].summary,
              body: entries[0].body,
              created_at: '2026-12-09T04:00:00Z',
            },
          ],
        })
      )
    );

    window.location.hash = '#memory/entries';
    await appStore.refresh();

    render(MemoryView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('coding-style');
    expect(screen.getByText('test-runner')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'repo:fleet' }));
    await waitFor(() => {
      expect(screen.queryByText('coding-style')).toBeNull();
    });
    expect(screen.getByText('test-runner')).toBeTruthy();

    const searchInput = screen.getByRole('searchbox', { name: 'Search memories' });
    await fireEvent.input(searchInput, { target: { value: 'nonexistent' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await screen.findByText('No memory entries match the current filter.');

    await fireEvent.input(searchInput, { target: { value: 'vitest' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await screen.findByText('test-runner');

    await fireEvent.input(searchInput, { target: { value: '' } });
    await fireEvent.click(screen.getByRole('button', { name: 'All scopes' }));
    await screen.findByText('coding-style');

    await fireEvent.click(screen.getByRole('button', { name: '+ New Memory' }));
    const newDialog = await screen.findByRole('dialog');
    expect(within(newDialog).getByText('New Memory Entry')).toBeTruthy();

    const createdEntry = {
      scope: 'global',
      key: 'lint-check',
      kind: 'reference',
      tier: 'searchable',
      status: 'active',
      summary: 'Run biome and oxlint',
      body: 'Verify lint checks before merge.',
      source: 'human',
      revision: 1,
      updated_at: '2026-12-09T05:00:00Z',
    };

    entries = [...entries, createdEntry];

    const createPromise = mockPostJson('/v1/memory', {
      action: 'created',
      memory: createdEntry,
    });

    await fireEvent.input(within(newDialog).getByLabelText('Key'), {
      target: { value: 'lint-check' },
    });
    await fireEvent.change(within(newDialog).getByLabelText('Kind'), {
      target: { value: 'reference' },
    });
    await fireEvent.change(within(newDialog).getByLabelText('Tier'), {
      target: { value: 'searchable' },
    });
    await fireEvent.input(within(newDialog).getByLabelText('Summary'), {
      target: { value: 'Run biome and oxlint' },
    });
    await fireEvent.input(within(newDialog).getByLabelText('Body'), {
      target: { value: 'Verify lint checks before merge.' },
    });
    await fireEvent.click(within(newDialog).getByRole('button', { name: 'Create Memory' }));

    expect(await createPromise).toEqual({
      scope: 'global',
      key: 'lint-check',
      kind: 'reference',
      tier: 'searchable',
      summary: 'Run biome and oxlint',
      body: 'Verify lint checks before merge.',
      source: 'human',
      locked: false,
      reason: 'web_create',
      enqueue_curate: false,
    });

    await screen.findByText('created global/lint-check');
    await screen.findByText('lint-check');

    await fireEvent.click(screen.getByText('coding-style'));
    const detailDialog = await screen.findByRole('dialog');
    expect(within(detailDialog).getByText('global/coding-style')).toBeTruthy();

    const updatedEntry = {
      ...entries[0],
      summary: 'Use ASD-STE100 simplified English',
      revision: 2,
    };

    entries = [updatedEntry, ...entries.slice(1)];

    const updatePromise = mockPostJson('/v1/memory', {
      action: 'updated',
      memory: updatedEntry,
    });

    await fireEvent.input(within(detailDialog).getByLabelText('Summary'), {
      target: { value: 'Use ASD-STE100 simplified English' },
    });
    await fireEvent.input(within(detailDialog).getByLabelText('Edit Reason'), {
      target: { value: 'clarified rule' },
    });
    await fireEvent.click(within(detailDialog).getByRole('button', { name: 'Save Changes' }));

    expect(await updatePromise).toEqual({
      scope: 'global',
      key: 'coding-style',
      kind: 'preference',
      tier: 'always',
      status: 'active',
      summary: 'Use ASD-STE100 simplified English',
      body: 'Keep responses under 20 words per sentence.',
      source: 'human',
      locked: false,
      expected_revision: 1,
      reason: 'clarified rule',
      enqueue_curate: false,
    });

    await screen.findByText('updated global/coding-style (rev 2)');

    entries = entries.filter((item) => item.key !== 'coding-style');
    const archivePromise = mockMethodJson('delete', '/v1/memory/item', { ok: true });

    await fireEvent.click(within(detailDialog).getByRole('button', { name: 'Archive (Opt-out)' }));
    const confirmDialog = await screen.findByRole('dialog');
    await fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Archive' }));

    expect(await archivePromise).toEqual({});
    await screen.findByText('Archived global/coding-style');
  });

  it('approves and rejects pending proposals and triggers a curator run', async () => {
    const proposals = [
      {
        id: 101,
        target_scope: 'global',
        target_key: 'prefer-pnpm',
        action: 'upsert',
        tier: 'always',
        status: 'pending',
        summary: 'Use pnpm for workspace scripts',
        reason: 'Observed repeated pnpm usage',
        body: 'Prefer pnpm over npm.',
        created_at: '2026-12-09T04:10:00Z',
      },
      {
        id: 102,
        target_scope: 'repo:fleet',
        target_key: 'stale-flag',
        action: 'archive',
        tier: 'searchable',
        status: 'pending',
        summary: 'Archive obsolete CLI flag note',
        reason: 'Flag removed in v2',
        body: 'Legacy --fast flag.',
        created_at: '2026-12-09T04:20:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'repo:fleet'] })),
      http.get('/v1/memory/proposals', () => HttpResponse.json({ proposals })),
      http.get('/v1/memory/curator', () =>
        HttpResponse.json({
          enabled: true,
          configured: true,
          provider: 'openrouter',
          model: 'anthropic/claude-sonnet-4',
          pending_jobs: 3,
          failed_jobs: 0,
          pending_proposals: 2,
          processed_count: 14,
        })
      )
    );

    window.location.hash = '#memory/proposals';
    await appStore.refresh();

    render(MemoryView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('#101 global/prefer-pnpm');
    expect(screen.getByText('#102 repo:fleet/stale-flag')).toBeTruthy();

    const approveCard = getCardArticleByText('#101 global/prefer-pnpm');
    const approvePromise = mockPostJson('/v1/memory/proposals/resolve', { ok: true });

    await fireEvent.click(within(approveCard).getByRole('button', { name: 'Approve' }));
    expect(await approvePromise).toEqual({ id: 101, decision: 'approve' });
    await screen.findByText('Proposal #101 approved');

    const rejectCard = getCardArticleByText('#102 repo:fleet/stale-flag');
    const rejectPromise = mockPostJson('/v1/memory/proposals/resolve', { ok: true });

    await fireEvent.click(within(rejectCard).getByRole('button', { name: 'Reject' }));
    expect(await rejectPromise).toEqual({ id: 102, decision: 'reject' });
    await screen.findByText(/Proposal #102 reject/);

    await fireEvent.click(screen.getByRole('tab', { name: 'Curator' }));

    const runBtn = await screen.findByRole('button', { name: 'Run Curator Now' });

    const curatorRunPromise = mockPostJson('/v1/memory/curator/run', {
      reports: [
        {
          memory_scope: 'global',
          memory_key: 'prefer-pnpm',
          action: 'keep',
          applied: true,
          reason: 'Verified accurate',
        },
      ],
    });

    await fireEvent.click(runBtn);

    expect(await curatorRunPromise).toEqual({
      limit: 20,
      dry_run: false,
      include_all: false,
    });

    await screen.findByText('Curator ran on 1 item(s)');
    expect(screen.getByText('global/prefer-pnpm')).toBeTruthy();
    expect(screen.getByText('Verified accurate')).toBeTruthy();
  });

  it('preserves session card DOM nodes and open memory proposal details across background refresh', async () => {
    let ageSeconds = 10;
    let sessionsLoads = 0;

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/sessions', () => {
        sessionsLoads += 1;

        return HttpResponse.json({
          sessions: [
            {
              session_id: 'sess-stable',
              device: 'macbook',
              harness: 'claude',
              backend: 'rex',
              name: 'steady-agent',
              repo: 'fleet',
              state: 'working',
              live: true,
              state_age_seconds: ageSeconds,
              summary: 'Working steadily',
            },
          ],
        });
      })
    );

    window.location.hash = '#agents/sessions';
    await appStore.refresh();

    render(AgentsView);
    const cardBefore = (await screen.findByText('steady-agent')).closest('article');
    expect(cardBefore).toBeTruthy();

    ageSeconds = 25;
    const prevLoads = sessionsLoads;
    await appStore.refresh({ background: true });
    await waitFor(() => {
      expect(sessionsLoads).toBeGreaterThan(prevLoads);
    });
    await tick();

    expect(screen.getByText('steady-agent').closest('article')).toBe(cardBefore);

    cleanup();

    let proposalLoads = 0;

    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global'] })),
      http.get('/v1/memory/proposals', () => {
        proposalLoads += 1;

        return HttpResponse.json({
          proposals: [
            {
              id: 201,
              target_scope: 'global',
              target_key: 'keep-open',
              action: 'upsert',
              tier: 'always',
              status: 'pending',
              summary: 'Preserve open details state',
              reason: 'Background refresh check',
              body: 'Body should stay visible',
              created_at: '2026-12-09T04:10:00Z',
            },
          ],
        });
      })
    );

    window.location.hash = '#memory/proposals';
    await appStore.refresh();

    render(MemoryView);
    const summaryEl = await screen.findByText('Proposed Body');
    const detailsBefore = summaryEl.closest('details');
    expect(detailsBefore instanceof HTMLDetailsElement).toBe(true);

    if (detailsBefore instanceof HTMLDetailsElement) {
      detailsBefore.open = true;
    }

    const prevPropLoads = proposalLoads;
    await appStore.refresh({ background: true });
    await waitFor(() => {
      expect(proposalLoads).toBeGreaterThan(prevPropLoads);
    });
    await tick();

    const detailsAfter = screen.getByText('Proposed Body').closest('details');
    expect(detailsAfter).toBe(detailsBefore);
    expect(detailsAfter instanceof HTMLDetailsElement && detailsAfter.open).toBe(true);
  });

  it('retries failed initial session refresh and surfaces post-load errors in AgentsView and MemoryView', async () => {
    let failSessions = true;

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/agents/paths', () =>
        HttpResponse.json({ paths: [], repos: [], workspaces: {} })
      ),
      http.get('/v1/sessions', () => {
        if (failSessions) {
          return HttpResponse.json({ error: 'initial sessions failure' }, { status: 500 });
        }

        return HttpResponse.json({ sessions: buildSampleSessions() });
      })
    );

    window.location.hash = '#agents/sessions';
    await appStore.refresh();

    render(AgentsView);
    await screen.findByText(/initial sessions failure/i);

    failSessions = false;
    await appStore.refresh({ background: true });
    await screen.findByText('alpha-approver');

    failSessions = true;
    await appStore.refresh({ background: true });
    await screen.findByText(/initial sessions failure/i);
    expect(screen.getByText('alpha-approver')).toBeTruthy();

    cleanup();

    let failScopes = true;
    let failEntries = false;

    testServer.use(
      http.get('/v1/memory/scopes', () => {
        if (failScopes) {
          return HttpResponse.json({ error: 'scopes down' }, { status: 500 });
        }

        return HttpResponse.json({ scopes: ['global', 'repo:fleet'] });
      }),
      http.get('/v1/memory', () => {
        if (failEntries) {
          return HttpResponse.json({ error: 'entries refresh broken' }, { status: 500 });
        }

        return HttpResponse.json({
          memories: [
            {
              scope: 'repo:fleet',
              key: 'k1',
              kind: 'fact',
              tier: 'always',
              status: 'active',
              summary: 'Visible entry',
              body: 'Body text',
              revision: 1,
            },
          ],
        });
      })
    );

    window.location.hash = '#memory/entries';
    await appStore.refresh();

    render(ToastContainer);
    render(MemoryView);
    await screen.findByText('Visible entry');

    failScopes = false;
    await appStore.refresh({ background: true });
    await screen.findByRole('button', { name: 'repo:fleet' });

    failEntries = true;
    await appStore.refresh({ background: true });
    await screen.findByText(/entries refresh broken/i);
    expect(screen.getByText('Visible entry')).toBeTruthy();
  });

  it('renders Antigravity deep link on the Agents board and inside AgentInspectModal', async () => {
    const agyURL =
      'https://antigravity.google.com/r/48240b1a-v2?p=c%2F74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc';

    const agySession = {
      session_id: 'laptop:antigravity:74bf2893-9a8',
      name: 'agy-mobile-check',
      device: 'macbook',
      harness: 'antigravity',
      backend: 'app',
      full_raw_id: '74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc',
      remote_url: agyURL,
      repo: 'fleet',
      branch: 'main',
      live: true,
      state: 'waiting_permission',
      waiting_seconds: 12,
      summary: 'Awaiting approval',
      pending_action: { action_id: 'act-agy', tool: 'bash', detail: 'make test' },
      effective_capabilities: {
        remote_ui: 'antigravity_app_web',
        remote_approve: { ok: false, via: 'antigravity_app_web' },
      },
    };

    testServer.use(
      http.get('/v1/sessions', () => HttpResponse.json({ sessions: [agySession] })),
      http.get('/v1/sessions/laptop%3Aantigravity%3A74bf2893-9a8', () =>
        HttpResponse.json({ session: agySession })
      ),
      http.get('/v1/sessions/laptop%3Aantigravity%3A74bf2893-9a8/artifacts', () =>
        HttpResponse.json({ artifacts: [] })
      ),
      http.get('/v1/providers', () => HttpResponse.json(buildSampleProviders())),
      http.get('/v1/agents/paths', () => HttpResponse.json({ paths: [], repos: [] })),
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload()))
    );

    window.location.hash = '#fleet';
    await appStore.refresh();
    render(ModalHost);
    render(AgentsView);

    const cardLink = await screen.findByRole('link', { name: 'Antigravity ↗' });
    expect(cardLink.getAttribute('href')).toBe(agyURL);

    await fireEvent.click(screen.getByText('agy-mobile-check'));
    const dialog = await screen.findByRole('dialog');
    const modalLinks = within(dialog).getAllByRole('link', { name: 'Antigravity ↗' });
    expect(modalLinks.length).toBeGreaterThanOrEqual(1);

    for (const anchor of modalLinks) {
      expect(anchor.getAttribute('href')).toBe(agyURL);
    }
  });
});
