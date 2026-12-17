import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { mockPostJson, setupFleetTestServer, testServer } from '../../../test-server.test-utils';
import SessionQuickSpawn from './SessionQuickSpawn.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  localStorage.clear();
});

describe('SessionQuickSpawn', () => {
  it.each([
    { defaults: [], expected: ['workstation', 'other'] },
    { defaults: ['laptop', 'workstation'], expected: ['workstation'] },
  ])(
    'limits Auto to the machines tracking the selected directory with defaults $defaults',
    async ({ defaults, expected }) => {
      const names = ['laptop', 'workstation', 'other'];
      testServer.use(
        http.get('/v1/providers', () =>
          HttpResponse.json({
            config: { default_devices: defaults },
            nodes: names.map((device) => ({ device, online: true })),
          })
        ),
        http.get('/v1/devices', () =>
          HttpResponse.json({ devices: names.map((name) => ({ name })) })
        ),
        http.get('/v1/agents/paths', () =>
          HttpResponse.json({
            paths: ['workstation', 'other'].map((device) => ({
              device,
              path: '/home/user/projects/api',
              tilde_path: '~/projects/api',
              repo: 'api',
            })),
          })
        )
      );
      render(SessionQuickSpawn, {
        props: {
          spawnOpen: true,
          getStorage: () => localStorage,
          onMergeDeviceIPs: () => undefined,
          onClose: () => undefined,
          onSpawned: () => undefined,
        },
      });
      await fireEvent.click(await screen.findByRole('button', { name: /api.*workstation/ }));
      const request = mockPostJson('/v1/sessions/spawn', { target_device: 'workstation' });
      await fireEvent.click(screen.getByRole('button', { name: 'Spawn' }));
      expect(await request).toMatchObject({
        repo_path: '~/projects/api',
        devices: expected,
      });
    }
  );

  it('clears prompt and session name after a succeeded spawn while preserving input on failure', async () => {
    let spawnedCount = 0;

    testServer.use(
      http.get('/v1/providers', () =>
        HttpResponse.json({
          config: { default_devices: ['macbook'] },
          nodes: [{ device: 'macbook', online: true, live_sessions: 1 }],
        })
      ),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [{ name: 'macbook', online: true }],
        })
      ),
      http.get('/v1/agents/paths', () =>
        HttpResponse.json({
          paths: [],
          repos: [{ name: 'fleet', path: '~/workspace/fleet', device: 'macbook' }],
          workspaces: { macbook: '~/workspace' },
        })
      )
    );

    const view = render(SessionQuickSpawn, {
      props: {
        spawnOpen: false,
        getStorage: () => localStorage,
        onMergeDeviceIPs: () => undefined,
        onClose: () => {
          void view.rerender({ spawnOpen: false });
        },
        onSpawned: () => {
          spawnedCount += 1;
          void view.rerender({ spawnOpen: false });
        },
      },
    });

    await view.rerender({ spawnOpen: true });
    await screen.findByText('Quick Spawn');

    const promptInput = await screen.findByRole<HTMLTextAreaElement>('textbox', {
      name: 'Initial prompt',
    });

    const nameInput = screen.getByRole<HTMLInputElement>('textbox', { name: 'Session name' });

    await fireEvent.input(promptInput, { target: { value: 'Investigate flaky test' } });
    await fireEvent.input(nameInput, { target: { value: 'flake-fix' } });

    const spawnPromise = mockPostJson('/v1/sessions/spawn', {
      harness: 'claude',
      backend: 'rex',
      session_name: 'flake-fix',
      target_device: 'macbook',
      session: {
        session_id: 'sess-2',
        device: 'macbook',
        harness: 'claude',
        backend: 'rex',
        name: 'flake-fix',
        repo: 'fleet',
        state: 'working',
        live: true,
      },
    });

    await fireEvent.click(screen.getByRole('button', { name: /^Spawn$/ }));
    const req = await spawnPromise;
    expect(req.prompt).toBe('Investigate flaky test');
    expect(req.name).toBe('flake-fix');

    await waitFor(() => {
      expect(spawnedCount).toBe(1);
      expect(screen.queryByText('Quick Spawn')).toBeNull();
    });

    await view.rerender({ spawnOpen: true });
    await screen.findByText('Quick Spawn');

    expect(screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Initial prompt' }).value).toBe(
      ''
    );
    expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Session name' }).value).toBe('');

    await fireEvent.input(
      screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Initial prompt' }),
      {
        target: { value: 'Keep on error' },
      }
    );
    await fireEvent.input(screen.getByRole<HTMLInputElement>('textbox', { name: 'Session name' }), {
      target: { value: 'keep-name' },
    });

    testServer.use(
      http.post('/v1/sessions/spawn', () =>
        HttpResponse.json({ error: 'device offline' }, { status: 500 })
      )
    );

    await fireEvent.click(screen.getByRole('button', { name: /^Spawn$/ }));
    await screen.findByText('device offline');

    expect(screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Initial prompt' }).value).toBe(
      'Keep on error'
    );
    expect(screen.getByRole<HTMLInputElement>('textbox', { name: 'Session name' }).value).toBe(
      'keep-name'
    );
  });
});
