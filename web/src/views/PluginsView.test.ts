// oxlint-disable landmines/colocated-tests -- test targets src/views/PluginsView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { getStringProp, type JsonObject, parseJsonObject } from '../lib/decode';
import type { InstalledPlugin, PluginDoctorEntry } from '../lib/plugins';
import { appStore } from '../lib/stores/app.svelte';
import {
  buildOverviewPayload,
  mockMethodJson,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../test-server.test-utils';
import PluginsView from './PluginsView.svelte';

setupFleetTestServer();

const POCKET_ID_PLUGIN: InstalledPlugin = {
  dir: '/var/lib/fleet/plugins/pocket-id',
  manifest: {
    name: 'pocket-id',
    version: '1.0.0',
    description: 'Passkey-first OIDC identity provider',
    source: 'builtin:pocket-id',
    service: {
      upstream: 'http://127.0.0.1:1411',
      health: '/healthz',
      command: ['./runtime/pocket-id'],
      env: { HOST: '127.0.0.1', PORT: '1411' },
    },
    edge: {
      subdomain: 'auth',
      exposure: 'mesh_only',
    },
    secrets: {
      vault: 'FleetAgent',
      item: 'plugin-pocket-id',
      fields: [
        {
          env: 'ENCRYPTION_KEY',
          field: 'encryption_key',
          required: true,
          generate: 'hex32',
          description: 'Encryption key',
        },
        {
          env: 'ADMIN_API_KEY',
          field: 'admin_api_key',
          required: true,
          description: 'Admin bootstrap token',
        },
      ],
    },
    skills: ['./skills/auth'],
  },
};

const NOTES_PLUGIN: InstalledPlugin = {
  dir: '/var/lib/fleet/plugins/notes',
  manifest: {
    name: 'notes',
    version: '2.1.0',
    description: 'Structured notes with schema store',
    source: 'github:acme/notes-plugin',
    service: {
      upstream: 'http://127.0.0.1:19001',
      health: '/healthz',
      command: ['./runtime/notes'],
    },
    storage: {
      collections: {
        items: {
          schema: 'schemas/item.schema.json',
          search_fields: ['title', 'body'],
          filter_fields: ['status'],
        },
      },
    },
    mcp: {
      url: 'http://127.0.0.1:19001/mcp',
      transport: 'streamable-http',
    },
  },
};

const DEFAULT_DOCTOR: PluginDoctorEntry[] = [
  {
    name: 'pocket-id',
    subdomain: 'auth',
    health_url: 'http://127.0.0.1:1411/healthz',
    status_code: 200,
    healthy: true,
    release_tag: 'v1.0.0',
  },
  {
    name: 'notes',
    health_url: 'http://127.0.0.1:19001/healthz',
    status_code: 503,
    healthy: false,
    error: 'upstream returned 503',
    release_tag: 'v2.1.0',
  },
];

function setupPluginFixtures(plugins = [POCKET_ID_PLUGIN, NOTES_PLUGIN], doctor = DEFAULT_DOCTOR) {
  testServer.use(
    http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
    http.get('/v1/plugins', () => HttpResponse.json({ plugins })),
    http.get('/v1/plugins/doctor', ({ request }) => {
      const url = new URL(request.url);
      const name = url.searchParams.get('name');
      const filtered = name ? doctor.filter((d) => d.name === name) : doctor;

      return HttpResponse.json({
        healthy: filtered.every((d) => d.healthy),
        plugins: filtered,
      });
    }),
    http.get('/v1/plugins/:name', ({ params }) => {
      const target = plugins.find((p) => p.manifest.name === params.name);

      if (!target) {
        return HttpResponse.json({ error: 'plugin not installed' }, { status: 404 });
      }

      return HttpResponse.json({
        plugin: target,
        release: {
          source: target.manifest.source || 'local',
          tag: 'v1.0.0',
          asset_name: `${target.manifest.name}_darwin_arm64`,
          sha256: 'abcdef0123456789abcdef0123456789',
          installed_at: '2026-12-09T20:00:00Z',
          checked_at: '2026-12-09T22:00:00Z',
        },
      });
    })
  );
}

afterEach(() => {
  while (appStore.modalOpen) {
    appStore.closeModal();
  }

  for (const toastItem of appStore.toasts) {
    appStore.dismissToast(toastItem.id);
  }

  cleanup();
  window.location.hash = '';
});

describe('PluginsView', () => {
  it('renders plugins with doctor badges, edge links, search, and filter chips', async () => {
    setupPluginFixtures();

    window.location.hash = '#plugins';
    await appStore.refresh();

    render(PluginsView);

    await screen.findByText('pocket-id');
    expect(screen.getByText('notes')).toBeTruthy();
    await screen.findByText('healthy');
    await screen.findByText('unhealthy');
    expect(screen.getByText('upstream returned 503')).toBeTruthy();

    const edgeLink = screen.getByRole('link', { name: 'https://auth.fleet.example.com' });
    expect(edgeLink.getAttribute('href')).toBe('https://auth.fleet.example.com');

    await fireEvent.click(screen.getByRole('button', { name: /Store/i }));
    expect(screen.queryByText('pocket-id')).toBeNull();
    expect(screen.getByText('notes')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /^Healthy/i }));
    expect(screen.getByText('pocket-id')).toBeTruthy();
    expect(screen.queryByText('notes')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^All/i }));
    const searchInput = screen.getByLabelText('Search plugins');
    await fireEvent.input(searchInput, { target: { value: 'passkey' } });
    expect(screen.getByText('pocket-id')).toBeTruthy();
    expect(screen.queryByText('notes')).toBeNull();
  });

  it('navigates into plugin detail view and switches between Overview and Manifest tabs', async () => {
    setupPluginFixtures();

    window.location.hash = '#plugins/pocket-id';
    await appStore.refresh();

    let currentSub = 'pocket-id';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    await screen.findByText('Service & Health');
    expect(screen.getByText('http://127.0.0.1:1411')).toBeTruthy();
    expect(screen.getByText('ENCRYPTION_KEY')).toBeTruthy();

    await fireEvent.click(screen.getByRole('tab', { name: 'Manifest' }));
    await screen.findByText('manifest.json');
    expect(screen.getByText(/"upstream": "http:\/\/127\.0\.0\.1:1411"/)).toBeTruthy();
  });

  it('installs via GitHub release and built-in pocket-id catalog in PluginInstallModal', async () => {
    setupPluginFixtures([]);

    const installBodies: unknown[] = [];

    testServer.use(
      http.post('/v1/plugins/install', async ({ request }) => {
        const text = await request.text();
        const body = text ? parseJsonObject(text) : null;
        installBodies.push(body);

        return HttpResponse.json({
          plugin: POCKET_ID_PLUGIN,
          release: { source: 'builtin:pocket-id', tag: 'v1.0.0' },
        });
      })
    );

    window.location.hash = '#plugins';
    await appStore.refresh();

    render(PluginsView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('No plugins installed');
    await fireEvent.click(screen.getAllByRole('button', { name: 'Install Plugin' })[0]);

    const dialog = await screen.findByRole('dialog');
    const ghInput = within(dialog).getByLabelText(/GitHub Release Target/i);
    await fireEvent.input(ghInput, { target: { value: 'github:acme/demo@v1.2.0' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Install Plugin' }));

    await waitFor(() => {
      expect(installBodies.length).toBe(1);
    });
    expect(installBodies[0]).toEqual({
      target: 'github:acme/demo@v1.2.0',
      no_service: false,
    });

    await fireEvent.click(screen.getAllByRole('button', { name: 'Install Plugin' })[0]);
    const builtinDialog = await screen.findByRole('dialog');
    await fireEvent.click(within(builtinDialog).getByRole('tab', { name: 'Built-in Catalog' }));

    const domainInput = within(builtinDialog).getByLabelText<HTMLInputElement>(/Mesh Domain/i);
    expect(domainInput.value).toBe('fleet.example.com');

    await fireEvent.click(within(builtinDialog).getByRole('button', { name: 'Install Plugin' }));

    await waitFor(() => {
      expect(installBodies.length).toBe(2);
    });
    expect(installBodies[1]).toEqual({
      target: 'pocket-id',
      domain: 'fleet.example.com',
      app_url: '',
      no_service: false,
    });
  });

  it('handles 422 missing_fields in PluginSetupModal and retries with user overrides', async () => {
    setupPluginFixtures([POCKET_ID_PLUGIN], [DEFAULT_DOCTOR[0]]);

    const setupRequests: unknown[] = [];

    testServer.use(
      http.post('/v1/plugins/setup', async ({ request }) => {
        const text = await request.text();
        const body = text ? parseJsonObject(text) : null;
        setupRequests.push(body);

        if (setupRequests.length === 1) {
          return HttpResponse.json(
            {
              error: 'missing required 1Password field "admin_api_key" (ADMIN_API_KEY)',
              missing_fields: [
                {
                  env: 'ADMIN_API_KEY',
                  field: 'admin_api_key',
                  required: true,
                  description: 'Admin bootstrap token',
                },
              ],
            },
            { status: 422 }
          );
        }

        return HttpResponse.json({
          summary: {
            vault: 'FleetAgent',
            item: 'plugin-pocket-id',
            created: true,
            written_fields: ['admin_api_key'],
            generated_fields: ['encryption_key'],
          },
        });
      })
    );

    window.location.hash = '#plugins';
    await appStore.refresh();

    render(PluginsView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('pocket-id');
    await fireEvent.click(screen.getByRole('button', { name: 'Setup Secrets' }));

    const dialog = await screen.findByRole('dialog');
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Run Setup' }));

    await within(dialog).findByText(/Required secrets missing:/i);
    const adminKeyInput = within(dialog).getByLabelText(/admin_api_key/i);
    await fireEvent.input(adminKeyInput, { target: { value: 'tok-secret-1' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Run Setup' }));

    await within(dialog).findByText(/Created 1Password item FleetAgent\/plugin-pocket-id/i);
    expect(within(dialog).getByText(/written: admin_api_key/i)).toBeTruthy();
    expect(within(dialog).getByText(/generated: encryption_key/i)).toBeTruthy();
    expect(setupRequests.length).toBe(2);
  });

  it('updates plugins and removes a plugin after confirm dialog', async () => {
    setupPluginFixtures([POCKET_ID_PLUGIN], [DEFAULT_DOCTOR[0]]);

    const updatePromise = mockPostJson('/v1/plugins/update', {
      results: [{ name: 'pocket-id', old_tag: 'v1.0.0', new_tag: 'v1.0.1', updated: true }],
    });

    const deletePromise = mockMethodJson('delete', '/v1/plugins/pocket-id', {
      removed: true,
      name: 'pocket-id',
    });

    window.location.hash = '#plugins';
    await appStore.refresh();

    render(PluginsView);
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('pocket-id');
    await fireEvent.click(screen.getByRole('button', { name: 'Update All' }));

    const updateReq = await updatePromise;
    expect(updateReq).toEqual({});
    await screen.findByText(/Updated 1 plugin\(s\)/i);

    await fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
    const confirmDialog = await screen.findByRole('dialog');
    await fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Remove' }));

    await deletePromise;
    await screen.findByText(/Removed plugin pocket-id/i);
  });

  it('supports Data Store CRUD/search and Logs tailing on admin detail view', async () => {
    setupPluginFixtures([NOTES_PLUGIN], [DEFAULT_DOCTOR[1]]);

    let records = [
      {
        collection: 'items',
        id: 'rec-1',
        data: { title: 'Initial Note', status: 'open' },
        created_at: '2026-12-09T20:00:00Z',
        updated_at: '2026-12-09T21:00:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/plugins/notes/store/collections', () =>
        HttpResponse.json({
          plugin: 'notes',
          collections: [
            {
              name: 'items',
              schema: 'schemas/item.schema.json',
              search_fields: ['title', 'body'],
              filter_fields: ['status'],
              count: records.length,
            },
          ],
        })
      ),
      http.get('/v1/plugins/notes/store/items', () => HttpResponse.json({ records })),
      http.get('/v1/plugins/notes/store/search', ({ request }) => {
        const q = (new URL(request.url).searchParams.get('q') || '').toLowerCase();
        const hits = records.filter((r) => JSON.stringify(r.data).toLowerCase().includes(q));

        return HttpResponse.json({ records: hits });
      }),
      http.put('/v1/plugins/notes/store/items/:id', async ({ params, request }) => {
        const id = String(params.id);
        const text = await request.text();
        const body = parseJsonObject(text) ?? {};

        const next = {
          collection: 'items',
          id,
          data: {
            title: getStringProp(body, 'title'),
            status: getStringProp(body, 'status'),
          },
          created_at: '2026-12-09T20:00:00Z',
          updated_at: '2026-12-09T22:30:00Z',
        };

        records = [...records.filter((r) => r.id !== id), next];

        return HttpResponse.json(next);
      }),
      http.delete('/v1/plugins/notes/store/items/:id', ({ params }) => {
        const id = String(params.id);
        records = records.filter((r) => r.id !== id);

        return HttpResponse.json({ deleted: true, collection: 'items', id });
      }),
      http.get('/v1/logs', ({ request }) => {
        const name = new URL(request.url).searchParams.get('name');

        return HttpResponse.json({
          name,
          path: '/var/lib/fleet/plugins/notes.log',
          exists: true,
          size: 48,
          updated_at: '2026-12-09T22:00:00Z',
          lines: ['notes server listening', 'sync completed'],
        });
      })
    );

    window.location.hash = '#plugins/notes/store';
    await appStore.refresh();

    let currentSub = 'notes/store';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('rec-1');

    const storeSearch = screen.getByLabelText(/Full-Text Search/i);
    await fireEvent.input(storeSearch, { target: { value: 'Initial' } });
    await screen.findByText('rec-1');
    await fireEvent.input(storeSearch, { target: { value: '' } });

    await fireEvent.click(screen.getByRole('button', { name: 'New Record' }));
    await fireEvent.input(screen.getByLabelText('Record ID'), { target: { value: 'rec-2' } });
    await fireEvent.input(screen.getByLabelText('JSON Payload'), {
      target: { value: '{"title":"Added Note","status":"done"}' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Record' }));

    await screen.findByText('rec-2');

    const row2 = screen.getByText('rec-2').closest('tr');
    expect(row2).toBeTruthy();

    if (row2) {
      await fireEvent.click(within(row2).getByRole('button', { name: 'Delete' }));
    }

    const confirmDialog = await screen.findByRole('dialog');
    await fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Delete' }));

    await waitFor(() => {
      expect(screen.queryByText('rec-2')).toBeNull();
    });

    await fireEvent.click(screen.getByRole('tab', { name: 'Logs' }));
    await screen.findByText(/notes server listening/);
    expect(screen.getByText(/sync completed/)).toBeTruthy();
  });

  it('hides admin actions and store/logs tabs for non-admin managed devices', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))),
      http.get('/v1/plugins', () => HttpResponse.json({ plugins: [NOTES_PLUGIN] })),
      http.get('/v1/plugins/doctor', () =>
        HttpResponse.json({ healthy: false, plugins: [DEFAULT_DOCTOR[1]] })
      ),
      http.get('/v1/plugins/notes', () =>
        HttpResponse.json({
          plugin: NOTES_PLUGIN,
          release: { source: 'github:acme/notes-plugin', tag: 'v2.1.0' },
        })
      )
    );

    window.location.hash = '#plugins';
    await appStore.refresh();

    let currentSub = '';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    await screen.findByText('notes');
    expect(screen.queryByRole('button', { name: 'Install Plugin' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Update All' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Restart' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Remove' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Run Doctor' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Inspect' }));
    await screen.findByText('Service & Health');
    expect(screen.queryByRole('button', { name: 'Restart' })).toBeNull();
    expect(screen.queryByRole('tab', { name: 'Data Store' })).toBeNull();
    expect(screen.queryByRole('tab', { name: 'Logs' })).toBeNull();
    expect(screen.getByRole('tab', { name: 'Manifest' })).toBeTruthy();
  });

  it('shows a warning toast when a plugin update is skipped for major version bump', async () => {
    setupPluginFixtures([POCKET_ID_PLUGIN], [DEFAULT_DOCTOR[0]]);

    const updatePromise = mockPostJson('/v1/plugins/update', {
      results: [
        {
          name: 'pocket-id',
          old_tag: 'v2.20.0',
          new_tag: 'v3.0.0',
          updated: false,
          skipped_reason:
            "major version bump v2.20.0 -> v3.0.0 blocked by auto-update; back up data and run 'fleet plugin install pocket-id@v3.0.0' to upgrade",
        },
      ],
    });

    window.location.hash = '#plugins';
    await appStore.refresh();

    render(PluginsView);
    render(ToastContainer);

    await screen.findByText('pocket-id');
    await fireEvent.click(screen.getByRole('button', { name: 'Update All' }));

    await updatePromise;
    await screen.findByText(/Skipped pocket-id: major version bump v2\.20\.0 -> v3\.0\.0/i);
  });

  it('restarts service plugins from card and detail views and hides Restart for non-service plugins', async () => {
    const noServicePlugin: InstalledPlugin = {
      dir: '/var/lib/fleet/plugins/skills-only',
      manifest: {
        name: 'skills-only',
        version: '1.0.0',
        description: 'Pure skill bundle without service command',
        skills: ['./skills/demo'],
      },
    };

    setupPluginFixtures(
      [POCKET_ID_PLUGIN, noServicePlugin],
      [
        DEFAULT_DOCTOR[0],
        {
          name: 'skills-only',
          healthy: true,
        },
      ]
    );

    let restartCount = 0;

    testServer.use(
      http.post('/v1/plugins/pocket-id/restart', () => {
        restartCount += 1;

        return HttpResponse.json({ restarted: true, name: 'pocket-id' });
      })
    );

    window.location.hash = '#plugins';
    await appStore.refresh();

    let currentSub = '';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    render(ToastContainer);

    await screen.findByText('pocket-id');
    await screen.findByText('skills-only');

    const restartButtons = screen.getAllByRole('button', { name: 'Restart' });
    expect(restartButtons.length).toBe(1);

    await fireEvent.click(restartButtons[0]);
    await waitFor(() => {
      expect(restartCount).toBe(1);
    });
    await screen.findByText(/Restarted plugin pocket-id/i);

    const inspectButtons = screen.getAllByRole('button', { name: 'Inspect' });
    await fireEvent.click(inspectButtons[0]);
    await screen.findByText('Service & Health');

    const detailRestart = screen.getByRole('button', { name: 'Restart' });
    await fireEvent.click(detailRestart);
    await waitFor(() => {
      expect(restartCount).toBe(2);
    });
  });

  it('renders Config tab for plugins declaring manifest.config and saves config via PUT', async () => {
    const configurablePlugin: InstalledPlugin = {
      dir: '/var/lib/fleet/plugins/big-boi',
      manifest: {
        name: 'big-boi',
        version: '2.0.0',
        description: 'Second brain plugin',
        config: {
          schema: 'schemas/config.schema.json',
          reload_url: 'http://127.0.0.1:7810/internal/config-reload',
        },
      },
    };

    setupPluginFixtures([configurablePlugin], [{ name: 'big-boi', healthy: true }]);

    let savedBody: JsonObject | null = null;

    testServer.use(
      http.get('/v1/plugins/big-boi/config', () =>
        HttpResponse.json({
          plugin: 'big-boi',
          schema: {
            type: 'object',
            properties: {
              vault: {
                type: 'object',
                properties: {
                  enabled: { type: 'boolean', description: 'Enable personal vault' },
                  path: { type: 'string', description: 'Vault directory path' },
                  autoWriteDirs: { type: 'array', items: { type: 'string' } },
                },
              },
            },
          },
          config: {
            vault: {
              enabled: true,
              path: '~/personal-vault',
              autoWriteDirs: ['Inbox'],
            },
          },
          reload_url: 'http://127.0.0.1:7810/internal/config-reload',
        })
      ),
      http.put('/v1/plugins/big-boi/config', async ({ request }) => {
        const text = await request.text();
        savedBody = text ? parseJsonObject(text) : null;

        return HttpResponse.json({
          plugin: 'big-boi',
          config: {
            vault: {
              enabled: true,
              path: '~/obsidian-personal',
              autoWriteDirs: ['Inbox'],
            },
          },
          updated_at: '2026-12-11T12:00:00Z',
          reloaded: true,
        });
      })
    );

    window.location.hash = '#plugins/big-boi';
    await appStore.refresh();

    let currentSub = 'big-boi';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    render(ToastContainer);

    await fireEvent.click(await screen.findByRole('tab', { name: 'Config' }));
    const pathInput = await screen.findByLabelText('vault.path');

    if (!(pathInput instanceof HTMLInputElement)) {
      throw new Error('expected vault.path HTMLInputElement');
    }

    expect(pathInput.value).toBe('~/personal-vault');

    await fireEvent.change(pathInput, { target: { value: '~/obsidian-personal' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Config' }));

    await waitFor(() => {
      expect(savedBody).toEqual({
        config: {
          vault: {
            enabled: true,
            path: '~/obsidian-personal',
            autoWriteDirs: ['Inbox'],
          },
        },
      });
    });
    await screen.findByText(/Saved & reloaded big-boi/i);
  });

  it('displays cross-linked MCP, skill, and event integrations matrix and gracefully degrades on 503', async () => {
    const multiMcpPlugin: InstalledPlugin = {
      dir: '/var/lib/fleet/plugins/big-boi',
      manifest: {
        name: 'big-boi',
        version: '2.1.0',
        description: 'Personal second brain and domain hub',
        edge: {
          subdomain: 'bigboi',
          exposure: 'mesh_only',
        },
        mcp: {
          url: 'http://127.0.0.1:7810/mcp',
          transport: 'streamable-http',
          exposure: 'personal_devices',
          load_mode: 'default',
          approval_policy: 'writes_only',
        },
        mcp_servers: [
          {
            name: 'big-boi-gsuite',
            url: 'http://127.0.0.1:7810/mcp/gsuite',
            exposure: 'personal_devices',
            load_mode: 'on_demand',
            approval_policy: 'writes_only',
          },
          {
            name: 'big-boi-github',
            url: 'http://127.0.0.1:7810/mcp/github',
            exposure: 'tagged',
            tags: ['personal'],
            load_mode: 'on_demand',
            approval_policy: 'all',
          },
          {
            name: 'big-boi-doordash',
            url: 'http://127.0.0.1:7810/mcp/doordash',
            exposure: 'tagged',
            tags: ['personal'],
            load_mode: 'on_demand',
            approval_policy: 'all',
          },
        ],
        events: {
          emits_prefix: 'bigboi.',
          push_sources: [
            {
              name: 'github',
              kind: 'plugin_webhook',
              forward_only: true,
              forward_url: 'http://127.0.0.1:7810/webhooks/github',
              default_channel: 'general',
              enabled: true,
            },
          ],
          pull_sources: [
            {
              name: 'bluesky',
              kind: 'plugin_pull',
              interval_minutes: 5,
              url: 'http://127.0.0.1:7810/internal/pull/bluesky',
              default_channel: 'general',
              enabled: true,
            },
          ],
        },
      },
    };

    setupPluginFixtures([multiMcpPlugin], [{ name: 'big-boi', healthy: true }]);

    let restartedServer = '';

    testServer.use(
      http.get('/v1/assistant/mcp', () =>
        HttpResponse.json({
          servers: [
            {
              name: 'big-boi',
              transport: 'streamable-http',
              enabled: true,
              load_mode: 'default',
            },
            {
              name: 'big-boi-gsuite',
              transport: 'streamable-http',
              enabled: true,
              load_mode: 'on_demand',
              oauth: { enabled: true },
            },
            {
              name: 'big-boi-github',
              transport: 'streamable-http',
              enabled: true,
              load_mode: 'on_demand',
            },
            {
              name: 'big-boi-doordash',
              transport: 'streamable-http',
              enabled: true,
              load_mode: 'on_demand',
            },
          ],
          statuses: [
            {
              name: 'big-boi',
              enabled: true,
              connected: true,
              tool_count: 5,
            },
            {
              name: 'big-boi-gsuite',
              enabled: true,
              connected: false,
            },
            {
              name: 'big-boi-github',
              enabled: true,
              connected: true,
              tool_count: 4,
            },
            {
              name: 'big-boi-doordash',
              enabled: true,
              connected: false,
              error: 'upstream timeout',
            },
          ],
        })
      ),
      http.get('/v1/assistant/skills', () =>
        HttpResponse.json({
          skills: [
            {
              name: 'big-boi',
              plugin_name: 'big-boi',
              mcp_servers: ['big-boi'],
            },
            {
              name: 'big-boi-gsuite',
              plugin_name: 'big-boi',
              mcp_servers: ['big-boi-gsuite'],
            },
            {
              name: 'big-boi-digest',
              plugin_name: 'big-boi',
              exposure: 'personal_devices',
            },
          ],
        })
      ),
      http.get('/v1/assistant/skills/big-boi-gsuite', () =>
        HttpResponse.json({
          skill: {
            name: 'big-boi-gsuite',
            plugin_name: 'big-boi',
            mcp_servers: ['big-boi-gsuite'],
            content: '---\nname: big-boi-gsuite\n---\n# GSuite\n',
          },
        })
      ),
      http.post('/v1/assistant/mcp/:name/restart', ({ params }) => {
        restartedServer = String(params.name);

        return HttpResponse.json({ ok: true });
      })
    );

    window.location.hash = '#plugins';
    await appStore.refresh();

    let currentSub = '';

    const { rerender } = render(PluginsView, {
      props: {
        subRoute: currentSub,
        ctx: {
          navigate: (hash: string) => {
            window.location.hash = hash;
            currentSub = hash.replace(/^#plugins\/?/, '');
            void rerender({ subRoute: currentSub });
          },
        },
      },
    });

    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('big-boi');
    expect(screen.getByText('mcp:4')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Inspect' }));

    await screen.findByText('MCP Servers & Bound Skills');
    expect(screen.getByText('4 MCP')).toBeTruthy();
    await screen.findByText('connected · 5 tool(s)');
    expect(screen.getByText('on_demand · dormant')).toBeTruthy();
    expect(screen.getByText('upstream timeout')).toBeTruthy();
    expect(screen.getByText('oauth:disconnected')).toBeTruthy();
    expect(screen.getByText('push:github')).toBeTruthy();
    expect(screen.getByText('forward_only')).toBeTruthy();
    expect(screen.getByText('every 5m')).toBeTruthy();

    const gsuiteSkillBtn = await screen.findByRole('button', { name: 'big-boi-gsuite' });
    await fireEvent.click(gsuiteSkillBtn);
    await screen.findByText('Edit big-boi-gsuite');
    await fireEvent.click(screen.getByRole('button', { name: 'Close modal' }));

    const tableRows = screen.getAllByRole('row');
    const primaryRow = tableRows.find((r) => within(r).queryByText('primary') !== null);

    if (!primaryRow) {
      throw new Error('expected primary MCP row');
    }

    await fireEvent.click(within(primaryRow).getByRole('button', { name: 'Restart' }));

    await waitFor(() => {
      expect(restartedServer).toBe('big-boi');
    });
    await screen.findByText(/Restarted MCP big-boi/i);

    testServer.use(
      http.get('/v1/assistant/mcp', () =>
        HttpResponse.json({ error: 'assistant disabled' }, { status: 503 })
      )
    );

    await fireEvent.click(await screen.findByRole('button', { name: 'Refresh Status' }));
    await screen.findByText(/Live MCP status unavailable/i);
    expect(screen.getAllByText('manifest only').length).toBe(4);
    expect(screen.getByText('Event Sources')).toBeTruthy();
  });
});
