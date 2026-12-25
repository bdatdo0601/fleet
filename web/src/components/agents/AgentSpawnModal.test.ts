// oxlint-disable landmines/colocated-tests -- test targets src/components/agents/AgentSpawnModal.svelte
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { appStore } from '../../lib/stores/app.svelte';
import type { AgentRoutingConfig, PathsCatalog, ProviderNode } from '../../lib/types';
import { mockPostJson, setupFleetTestServer, testServer } from '../../test-server.test-utils';
import AgentSpawnModal from './AgentSpawnModal.svelte';

setupFleetTestServer();

const SAMPLE_NODES: ProviderNode[] = [
  { device: 'laptop', online: true, live_sessions: 2 },
  { device: 'studio', online: false, live_sessions: 0 },
];

const SAMPLE_CONFIG: AgentRoutingConfig = {
  default_devices: ['laptop'],
  default_strategy: 'least_agents',
  default_policy: 'auto',
  devices: {
    laptop: { workspace_dir: '~/workspace' },
    studio: { workspace_dir: '~/workspace' },
  },
};

function buildCatalog() {
  return {
    repos: ['fleet', 'docs', 'infra', 'mobile', 'site'],
    workspaces: { laptop: ['~/workspace'], studio: ['~/workspace'] },
    paths: [
      {
        device: 'laptop',
        path: '/Users/dev/workspace/fleet',
        subpath: 'fleet',
        repo: 'fleet',
        last_seen: '2026-12-25T10:00:00Z',
        use_count: 5,
      },
      {
        device: 'studio',
        path: '/Users/dev/workspace/fleet',
        subpath: 'fleet',
        repo: 'fleet',
        last_seen: '2026-12-25T09:00:00Z',
        use_count: 2,
      },
      {
        device: 'laptop',
        path: '/Users/dev/worktrees/fleet/spawn-polish',
        subpath: 'worktrees/fleet/spawn-polish',
        repo: 'fleet',
        last_seen: '2026-12-25T08:00:00Z',
        use_count: 1,
      },
      {
        device: 'laptop',
        path: '/Users/dev/workspace/docs',
        subpath: 'docs',
        repo: 'docs',
        last_seen: '2026-12-25T07:00:00Z',
        use_count: 1,
      },
      {
        device: 'laptop',
        path: '/Users/dev/workspace/infra',
        subpath: 'infra',
        repo: 'infra',
        last_seen: '2026-12-25T06:00:00Z',
        use_count: 1,
      },
      {
        device: 'studio',
        path: '/Users/dev/workspace/mobile',
        subpath: 'mobile',
        repo: 'mobile',
        last_seen: '2026-12-25T05:00:00Z',
        use_count: 1,
      },
    ],
  } satisfies PathsCatalog;
}

afterEach(() => {
  cleanup();
  appStore.closeModal();

  for (const toast of appStore.toasts.slice()) {
    appStore.dismissToast(toast.id);
  }
});

describe('AgentSpawnModal', () => {
  it('filters and selects saved directories, updates summary, and submits selected options', async () => {
    testServer.use(
      http.get('/v1/assistant/roles', () =>
        HttpResponse.json({
          roles: [{ slug: 'reviewer', name: 'Code Reviewer', source: 'global' }],
        })
      )
    );

    render(AgentSpawnModal, {
      props: {
        nodes: SAMPLE_NODES,
        devices: ['laptop', 'studio'],
        pathsCatalog: buildCatalog(),
        agentCfg: SAMPLE_CONFIG,
      },
    });

    const dirList = screen.getByRole('listbox', { name: 'Saved directories' });
    expect(within(dirList).getAllByRole('option')).toHaveLength(5);

    const filterInput = screen.getByRole('searchbox', { name: 'Filter directories' });
    await fireEvent.input(filterInput, { target: { value: 'spawn-polish' } });

    const filteredOptions = within(dirList).getAllByRole('option');
    expect(filteredOptions).toHaveLength(1);
    expect(filteredOptions[0].textContent).toContain('spawn-polish');
    expect(filteredOptions[0].textContent).toContain('fleet');

    await fireEvent.click(filteredOptions[0]);

    const dirInput = screen.getByLabelText('Directory / Repo');
    expect(dirInput instanceof HTMLInputElement && dirInput.value).toBe(
      'worktrees/fleet/spawn-polish'
    );
    expect(screen.getByRole('region', { name: 'Session configuration' }).textContent).toContain(
      'worktrees/fleet/spawn-polish'
    );

    await fireEvent.click(screen.getByRole('button', { name: 'Clear directory' }));
    expect(dirInput instanceof HTMLInputElement && dirInput.value).toBe('');

    await fireEvent.input(filterInput, { target: { value: '~/custom/project' } });
    await fireEvent.click(screen.getByRole('button', { name: /Use “~\/custom\/project” as path/ }));
    expect(dirInput instanceof HTMLInputElement && dirInput.value).toBe('~/custom/project');

    const providerGroup = screen.getByRole('group', { name: 'Provider / Harness' });
    await fireEvent.click(within(providerGroup).getByRole('button', { name: /Agy/i }));

    await fireEvent.click(screen.getByRole('button', { name: /studio/i }));
    expect(screen.getByText('Targeting studio')).toBeTruthy();

    await screen.findByRole('option', { name: 'Code Reviewer (global)' });
    await fireEvent.change(screen.getByLabelText('Agent Role (optional)'), {
      target: { value: 'reviewer' },
    });
    expect(screen.getByText('1 custom')).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Session configuration' }).textContent).toContain(
      'Role: Code Reviewer'
    );

    const spawnPromise = mockPostJson('/v1/sessions/spawn', {
      session_id: 'sess-99',
      session_name: 'custom-work',
      harness: 'agy',
      backend: 'app',
      target_device: 'studio',
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Spawn Session' }));
    expect(await spawnPromise).toEqual({
      source: 'ui',
      harness: 'agy',
      backend: 'auto',
      name: '',
      devices: ['studio'],
      strategy: '',
      policy: '',
      repo_path: '~/custom/project',
      prompt: '',
      role: 'reviewer',
    });
  });

  it('starts the directory browser collapsed when an initial repo_path is prefilled', () => {
    render(AgentSpawnModal, {
      props: {
        nodes: SAMPLE_NODES,
        devices: ['laptop'],
        initial: { repo_path: 'fleet' },
        pathsCatalog: buildCatalog(),
        agentCfg: SAMPLE_CONFIG,
      },
    });

    const toggle = screen.getByRole('button', { name: /Saved directories/i });
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('listbox', { name: 'Saved directories' })).toBeNull();
  });
});
