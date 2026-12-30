import {
  cleanup,
  configure,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterAll, afterEach, beforeAll, describe, expect, it } from 'vitest';
import App from './App.svelte';
import {
  buildOverviewPayload,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from './test-server.test-utils';

setupFleetTestServer();

beforeAll(() => {
  configure({ asyncUtilTimeout: 5000 });
});

afterAll(() => {
  configure({ asyncUtilTimeout: 1000 });
});

function isElementInert(el: Element | null) {
  return el instanceof HTMLElement && (el.hasAttribute('inert') || el.inert);
}

afterEach(() => {
  cleanup();
  window.location.hash = '';
  localStorage.clear();
});

describe('App shell routing and admin console integration', () => {
  it('loads overview, displays nav badges, toggles theme, closes modal on Escape, and enforces member guard', async () => {
    window.location.hash = '#overview';
    testServer.use(
      http.get('/v1/sessions', () =>
        HttpResponse.json({
          sessions: [
            {
              session_id: 'sess-1',
              device: 'macbook',
              harness: 'claude',
              repo: 'fleet',
              state: 'waiting_permission',
              waiting_seconds: 42,
              summary: 'Waiting for approval',
            },
          ],
          nodes: [],
        })
      )
    );

    render(App);

    await screen.findByText(/Waiting for approval/, undefined, { timeout: 5000 });
    expect(document.body.textContent).toContain('2');
    expect(document.body.textContent).toContain('3');

    const themeBtn = screen.getByRole('button', { name: /theme/i });
    await fireEvent.click(themeBtn);
    expect(['dark', 'light']).toContain(document.documentElement.getAttribute('data-theme'));

    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))));
    window.location.hash = '#devices';
    window.dispatchEvent(new HashChangeEvent('hashchange'));

    const refreshBtn = screen.getByRole('button', { name: /refresh/i });
    await fireEvent.click(refreshBtn);

    await waitFor(() => {
      expect(window.location.hash).toBe('#overview');
    });
    expect(screen.getByText(/Admin device required/i)).toBeTruthy();

    await fireEvent.keyDown(document, { key: 'Escape' });

    window.location.hash = '#agent/actions';
    window.dispatchEvent(new HashChangeEvent('hashchange'));

    await waitFor(() => {
      expect(window.location.hash).toBe('#overview');
    });
    expect(screen.getAllByText(/Admin device required/i)).toHaveLength(2);

    await fireEvent.keyDown(document, { key: 'Escape' });
  });

  it('navigates across Devices, Skills, Telemetry, and System routes and submits mutations', async () => {
    testServer.use(
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [
            {
              name: 'workstation',
              ip: '100.64.0.15',
              kind: 'managed',
              group: 'work',
              last_seen: new Date().toISOString(),
              not_after: '2028-01-01T00:00:00Z',
              client_version: '1.2.3',
            },
          ],
          ca_id: 'ca-1',
        })
      ),
      http.get('/v1/assistant/skills', () =>
        HttpResponse.json({
          skills: [
            {
              name: 'fleet-deploy',
              description: 'Deploy fleet release',
              body: '# Deploy',
              sync_to_fleet: true,
              editable: true,
            },
          ],
        })
      ),
      http.get('/v1/assistant/composer/actions', () =>
        HttpResponse.json({
          actions: [
            {
              id: 'remind_me',
              source: 'builtin',
              enabled: true,
              label: 'Set reminder',
              description: 'Create a reminder',
              trigger: 'Remind me about a task',
              target_kind: 'builtin',
              target_ref: 'reminder_create',
              execution_policy: 'auto',
              transcript_mode: 'silent_toast',
            },
          ],
          decision_model: 'qwen/jev',
          extraction_model: 'qwen/clairic',
        })
      ),
      http.get('/v1/ddns', () =>
        HttpResponse.json({
          configured: true,
          name: 'fleet.example.com',
          zone_id: 'zone-1',
          public_ip: '1.2.3.4',
          dns_record: '1.2.3.4',
          in_sync: true,
        })
      )
    );

    const ddnsPromise = mockPostJson('/v1/ddns/sync', { changed: true, after: '1.2.3.4' });

    window.location.hash = '#devices';
    render(App);

    await screen.findByText('workstation');

    window.location.hash = '#skills';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('fleet-deploy');

    window.location.hash = '#actions';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('Set reminder');

    window.location.hash = '#telemetry';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByRole('heading', { name: 'Observability' }, { timeout: 5000 });

    window.location.hash = '#system';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findAllByText('fleet.example.com');

    const updateDnsBtn = await screen.findByRole('button', { name: /Sync DNS Now/i });
    await fireEvent.click(updateDnsBtn);

    const reqBody = await ddnsPromise;
    expect(reqBody).toEqual({});

    window.location.hash = '#plugins';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByRole('heading', { name: 'Plugins' });
    await screen.findByText('No plugins installed');
  });

  it('preserves rendered view DOM nodes and updates badges on same-route refresh', async () => {
    let uptime = 3600;
    let waiting = 1;

    testServer.use(
      http.get('/v1/overview', () => {
        const base = buildOverviewPayload(true);

        return HttpResponse.json({
          ...base,
          server: { ...base.server, uptime_seconds: uptime },
          agents: { ...base.agents, waiting },
        });
      })
    );

    window.location.hash = '#overview';
    render(App);

    const headingBefore = await screen.findByRole('heading', { name: 'Fleet Overview' });
    const cardBefore = (await screen.findByText('AI Agents')).closest('a');
    expect(cardBefore).toBeTruthy();

    uptime = 3615;
    waiting = 7;

    await fireEvent.click(screen.getByRole('button', { name: /Refresh data/i }));

    await screen.findByText('7 waiting');

    waiting = 8;
    window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
    await screen.findByText('8 waiting');
    expect(screen.getByRole('heading', { name: 'Fleet Overview' })).toBe(headingBefore);
    expect(screen.getByText('AI Agents').closest('a')).toBe(cardBefore);
  });

  it('keeps #side-nav consistent across #overview and #chat, toggles expansion, popover, and mobile drawer', async () => {
    window.location.hash = '#overview';
    render(App);

    await screen.findByRole('heading', { name: 'Fleet Overview' });

    expect(document.querySelector('#mobile-nav')).toBeNull();
    const sideNav = document.querySelector('#side-nav');
    const mainNav = sideNav?.querySelector('#main-nav');

    if (!(mainNav instanceof HTMLElement)) {
      throw new Error('#side-nav #main-nav missing');
    }

    const overviewLink = within(mainNav).getByRole('link', { name: /Overview/i });
    expect(overviewLink.getAttribute('aria-current')).toBe('page');

    const expandBtn = document.querySelector('#nav-expand-btn');

    if (!(expandBtn instanceof HTMLButtonElement)) {
      throw new Error('#nav-expand-btn missing');
    }

    expect(expandBtn.getAttribute('aria-expanded')).toBe('false');
    const reloadButton = screen.getByRole('button', { name: 'Hard reload' });
    expect(reloadButton.title).toBe('Hard reload');
    await fireEvent.click(expandBtn);
    expect(reloadButton.textContent).toContain('Hard reload');
    expect(expandBtn.getAttribute('aria-expanded')).toBe('true');
    expect(localStorage.getItem('fleet_nav_expanded')).toBe('1');

    const controlsToggle = document.querySelector('#controls-toggle');

    if (!(controlsToggle instanceof HTMLButtonElement)) {
      throw new Error('#controls-toggle missing');
    }

    await fireEvent.click(controlsToggle);
    const controlsPopover = document.querySelector('#nav-controls');
    expect(controlsPopover).toBeTruthy();
    expect(controlsPopover?.querySelector('#caller-badge')?.textContent).toContain('macbook');
    expect(controlsPopover?.querySelector('#refresh-select')).toBeTruthy();
    expect(controlsPopover?.querySelector('#notify-btn')).toBeTruthy();

    await fireEvent.keyDown(document, { key: 'Escape' });
    await waitFor(() => {
      expect(document.querySelector('#nav-controls')).toBeNull();
    });

    const mobileMenuBtns = screen.getAllByRole('button', { name: 'Open Fleet menu' });
    await fireEvent.click(mobileMenuBtns[0]);
    const drawerBackdrop = document.querySelector('#nav-drawer-backdrop');
    expect(drawerBackdrop?.getAttribute('aria-hidden')).toBe('false');
    const drawer = screen.getByRole('dialog', { name: 'Fleet Menu' });
    const drawerReload = within(drawer).getByRole('button', { name: 'Hard reload' });
    expect(drawerReload.title).toBe('Hard reload');

    await fireEvent.keyDown(document, { key: 'Escape' });
    await waitFor(() => {
      expect(drawerBackdrop?.getAttribute('aria-hidden')).toBe('true');
    });

    window.location.hash = '#chat';
    window.dispatchEvent(new HashChangeEvent('hashchange'));

    await waitFor(() => {
      expect(document.documentElement.classList.contains('view-chat')).toBe(true);
    });

    expect(document.querySelector('#side-nav')).toBe(sideNav);
    expect(screen.getByRole('button', { name: 'Hard reload' })).toBe(reloadButton);
    const chatLink = within(mainNav).getByRole('link', { name: /Chat/i });
    expect(chatLink.getAttribute('aria-current')).toBe('page');
    expect(overviewLink.getAttribute('aria-current')).toBeNull();
  });

  it('isolates Escape across stacked modals, sets background inert, traps focus, and restores drawer focus', async () => {
    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global'] })),
      http.get('/v1/memory', () =>
        HttpResponse.json({
          memories: [
            {
              scope: 'global',
              key: 'release-policy',
              kind: 'fact',
              tier: 'always',
              status: 'active',
              summary: 'Release rule summary',
              body: 'Full body text',
              source: 'human',
              revision: 1,
            },
          ],
        })
      ),
      http.get('/v1/memory/item', () =>
        HttpResponse.json({
          memory: {
            scope: 'global',
            key: 'release-policy',
            kind: 'fact',
            tier: 'always',
            status: 'active',
            summary: 'Release rule summary',
            body: 'Full body text',
            source: 'human',
            revision: 1,
          },
          history: [],
        })
      )
    );

    window.location.hash = '#memory';
    render(App);

    const entryCell = await screen.findByText('release-policy');
    const mainEl = document.querySelector('#app-main');
    const shellEl = mainEl?.closest('[class*="min-h-dvh"]') ?? null;
    expect(isElementInert(shellEl)).toBe(false);

    await fireEvent.click(entryCell);
    await screen.findByRole('button', { name: 'Save Changes' });
    expect(isElementInert(shellEl)).toBe(true);

    await fireEvent.click(screen.getByRole('button', { name: 'Archive' }));
    await screen.findByText(/Soft-archive global\/release-policy/i);

    let windowEscapeCount = 0;

    const onWinKey = (ev: KeyboardEvent) => {
      if (ev.key === 'Escape') {
        windowEscapeCount += 1;
      }
    };

    window.addEventListener('keydown', onWinKey);

    try {
      const backdrop = document.querySelector('#modal-backdrop');

      if (!backdrop) {
        throw new Error('#modal-backdrop missing');
      }

      await fireEvent.keyDown(backdrop, { key: 'Escape' });

      expect(windowEscapeCount).toBe(0);
      await waitFor(() => {
        expect(screen.queryByText(/Soft-archive global\/release-policy/i)).toBeNull();
      });
      expect(screen.getByRole('button', { name: 'Save Changes' })).toBeTruthy();
      expect(isElementInert(shellEl)).toBe(true);

      const closeBtn = document.querySelector('#modal-close');

      if (!(closeBtn instanceof HTMLElement)) {
        throw new Error('#modal-close missing');
      }

      closeBtn.focus();
      await fireEvent.keyDown(backdrop, { key: 'Tab' });
      expect(backdrop.contains(document.activeElement)).toBe(true);

      await fireEvent.keyDown(backdrop, { key: 'Escape' });
      await waitFor(() => {
        expect(backdrop.getAttribute('aria-hidden')).toBe('true');
      });
      expect(isElementInert(shellEl)).toBe(false);

      const menuBtn = screen.getAllByRole('button', { name: 'Open Fleet menu' })[0];
      menuBtn.focus();
      await fireEvent.click(menuBtn);
      await tick();

      const drawerBackdrop = document.querySelector('#nav-drawer-backdrop');
      const drawerClose = document.querySelector('#drawer-close');

      if (!drawerBackdrop) {
        throw new Error('#nav-drawer-backdrop missing');
      }

      expect(isElementInert(shellEl)).toBe(true);
      expect(document.activeElement).toBe(drawerClose);

      await fireEvent.keyDown(drawerBackdrop, { key: 'Escape' });
      await tick();
      await tick();
      expect(drawerBackdrop.getAttribute('aria-hidden')).toBe('true');
      expect(isElementInert(shellEl)).toBe(false);
      expect(document.activeElement).toBe(menuBtn);
    } finally {
      window.removeEventListener('keydown', onWinKey);
    }
  });

  it('renders consolidated 6-item sidebar, switches tabs in Overview/Agent/Fleet, and redirects #inbox/queue into Agent Triage', async () => {
    testServer.use(
      http.get('/v1/events', () => HttpResponse.json({ events: [], has_more: false })),
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({ channels: [{ id: 'general', title: '#general' }] })
      ),
      http.get('/v1/assistant/skills', () =>
        HttpResponse.json({
          skills: [{ name: 'fleet-deploy', description: 'Deploy skill', sync_to_fleet: true }],
        })
      ),
      http.get('/v1/assistant/composer/actions', () =>
        HttpResponse.json({
          actions: [
            {
              id: 'remind_me',
              source: 'builtin',
              enabled: true,
              label: 'Set reminder',
              description: 'Create a reminder',
              trigger: 'Remind me about a task',
              target_kind: 'builtin',
              target_ref: 'reminder_create',
              execution_policy: 'auto',
              transcript_mode: 'silent_toast',
            },
          ],
          decision_model: 'qwen/jev',
          extraction_model: 'qwen/clairic',
        })
      ),
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global'] })),
      http.get('/v1/memory', () =>
        HttpResponse.json({
          memories: [
            {
              scope: 'global',
              key: 'test-mem',
              kind: 'fact',
              tier: 'always',
              status: 'active',
              summary: 'Test memory summary',
              body: 'Body',
              source: 'human',
              revision: 1,
            },
          ],
        })
      ),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [
            {
              name: 'workstation',
              ip: '100.64.0.15',
              kind: 'managed',
              group: 'work',
              last_seen: new Date().toISOString(),
              not_after: '2028-01-01T00:00:00Z',
              client_version: '1.2.3',
            },
          ],
          ca_id: 'ca-1',
        })
      ),
      http.get('/v1/sessions', () =>
        HttpResponse.json({
          sessions: [
            {
              session_id: 'sess-fleet-1',
              name: 'fleet-worker',
              device: 'macbook',
              harness: 'claude',
              backend: 'rex',
              repo: 'fleet',
              state: 'working',
              live: true,
              summary: 'Active fleet session',
              updated_at: new Date().toISOString(),
            },
          ],
        })
      )
    );

    window.location.hash = '#overview';
    render(App);

    await screen.findByRole('heading', { name: 'Fleet Overview' });

    const mainNav = document.querySelector('#side-nav #main-nav');

    if (!(mainNav instanceof HTMLElement)) {
      throw new Error('#side-nav #main-nav missing');
    }

    const navLabels = within(mainNav)
      .getAllByRole('link')
      .map((el) => el.getAttribute('href'));

    expect(navLabels).toEqual(['#chat', '#overview', '#agent', '#fleet', '#plugins', '#system']);

    await fireEvent.click(screen.getByRole('tab', { name: 'Observability' }));
    await screen.findByRole('heading', { name: 'Observability' }, { timeout: 5000 });

    await fireEvent.click(screen.getByRole('tab', { name: 'Event Stream' }));
    await screen.findByRole('heading', { name: 'Event Stream' });

    await fireEvent.click(within(mainNav).getByRole('link', { name: /^Agent/i }));
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByRole('heading', { name: /^Agent$/ }, { timeout: 5000 });
    await screen.findByText('fleet-deploy');

    const agentTabs = screen.getByRole('tablist', { name: 'Agent workspace sections' });
    await fireEvent.click(within(agentTabs).getByRole('tab', { name: /^Tools$/i }));
    expect(window.location.hash).toBe('#agent/tools');

    await fireEvent.click(within(agentTabs).getByRole('tab', { name: /^Memory/i }));
    await screen.findByText('test-mem');

    await fireEvent.click(within(agentTabs).getByRole('tab', { name: /^Actions$/i }));
    await screen.findByText('Set reminder');
    expect(window.location.hash).toBe('#agent/actions');

    await fireEvent.click(within(mainNav).getByRole('link', { name: /^Fleet/i }));
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByRole('heading', { name: /^Fleet$/ }, { timeout: 5000 });
    await screen.findByText('fleet-worker');

    await fireEvent.click(screen.getByRole('tab', { name: 'Devices' }));
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('workstation');

    await fireEvent.click(screen.getByRole('tab', { name: 'Routing & Workspaces' }));
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('Machine Workspaces & Default Pool');

    window.location.hash = '#inbox/queue';
    window.dispatchEvent(new HashChangeEvent('hashchange'));

    const triageTabs = await screen.findByRole('tablist', { name: 'Triage console sections' });
    const digestsTab = within(triageTabs).getByRole('tab', { name: /Digests/ });
    expect(digestsTab.getAttribute('aria-selected')).toBe('true');
  });

  it('defaults Core-only admin to overview, hides chat nav, and renders Layer 2 setup cards', async () => {
    window.location.hash = '';

    const coreOnlyOverview = {
      ...buildOverviewPayload(true),
      assistant: { enabled: false, configured: false },
      layers: {
        core: {
          ready: true,
          tls: false,
          auth: false,
          auth_plugin_installed: false,
          observability: false,
          toolplane: true,
          events: true,
          memory: true,
        },
        assistant: {
          installed: false,
          running: false,
          enabled: false,
          configured: false,
        },
        plugins: {
          installed: 0,
          names: [],
        },
      },
    };

    let chatChannelsHit = 0;

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(coreOnlyOverview)),
      http.get('/v1/assistant/channels', () => {
        chatChannelsHit += 1;

        return HttpResponse.json({ channels: [] });
      })
    );

    render(App);

    await screen.findByRole('heading', { name: /Fleet Overview/i }, { timeout: 5000 });
    await screen.findByText('Fleet Layers');
    expect(screen.getByText('1. Core')).toBeTruthy();
    expect(screen.getByText('2. Assistant')).toBeTruthy();
    expect(screen.getByText('3. Plugins')).toBeTruthy();

    const mainNav = screen.getByRole('navigation', { name: 'Primary' });
    expect(within(mainNav).queryByRole('link', { name: /^Chat$/i })).toBeNull();

    window.location.hash = '#chat';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('Fleet Assistant is not configured');
    expect(screen.getByText('fleet setup assistant')).toBeTruthy();
    expect(chatChannelsHit).toBe(0);

    window.location.hash = '#agent';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    const agentTabs = await screen.findByRole('tablist', { name: 'Agent workspace sections' });
    expect(
      within(agentTabs)
        .getByRole('tab', { name: /^Tools$/i })
        .getAttribute('aria-selected')
    ).toBe('true');
    expect(within(agentTabs).queryByRole('tab', { name: /^Triage$/i })).toBeNull();

    window.location.hash = '#agent/triage';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('Event Triage requires Layer 2');
  });

  it('keeps chat nav visible and renders stopped state when Layer 2 is installed but unreachable', async () => {
    window.location.hash = '';

    const stoppedAssistantOverview = {
      ...buildOverviewPayload(true),
      assistant: { enabled: false, configured: false },
      layers: {
        core: {
          ready: true,
          tls: true,
          auth: true,
          auth_plugin_installed: true,
          observability: true,
          toolplane: true,
          events: true,
          memory: true,
        },
        assistant: {
          installed: true,
          running: false,
          enabled: false,
          configured: false,
        },
        plugins: {
          installed: 0,
          names: [],
        },
      },
    };

    let chatChannelsHit = 0;

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(stoppedAssistantOverview)),
      http.get('/v1/assistant/channels', () => {
        chatChannelsHit += 1;

        return HttpResponse.json({ channels: [] });
      })
    );

    render(App);

    await screen.findByRole('heading', { name: /Fleet Overview/i }, { timeout: 5000 });
    await screen.findByText('Stopped');
    expect(screen.getByText('sudo fleet sync')).toBeTruthy();

    const mainNav = screen.getByRole('navigation', { name: 'Primary' });
    expect(within(mainNav).getByRole('link', { name: /^Chat$/i })).toBeTruthy();

    window.location.hash = '#chat';
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    await screen.findByText('Fleet Assistant is stopped');
    expect(chatChannelsHit).toBe(0);
  });
});
