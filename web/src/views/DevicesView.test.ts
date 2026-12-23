// oxlint-disable landmines/colocated-tests -- test targets src/views/DevicesView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
import {
  setVncRfbFactoryForTest,
  type VncCredentials,
  type VncEventMap,
  type VncRfbClient,
} from '../lib/vncClient';
import {
  buildOverviewPayload,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../test-server.test-utils';
import DevicesView from './DevicesView.svelte';

setupFleetTestServer();

afterEach(() => {
  while (appStore.modalOpen) {
    appStore.closeModal();
  }

  for (const toastItem of appStore.toasts) {
    appStore.dismissToast(toastItem.id);
  }

  cleanup();
  setVncRfbFactoryForTest(null);
});

describe('DevicesView', () => {
  it('renders device tags and updates tags via SetTagsModal', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'laptop',
              ip: '10.213.0.2',
              kind: 'mac',
              group: 'admin',
              profile: 'personal',
              tags: ['laptop', 'home'],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    const setTagsReq = mockPostJson('/v1/set-tags', {
      ok: true,
      name: 'laptop',
      tags: ['laptop', 'gpu'],
    });

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    expect(within(table).getByText('#laptop')).toBeTruthy();
    expect(within(table).getByText('#home')).toBeTruthy();

    await fireEvent.click(within(table).getByRole('button', { name: 'Tags' }));

    const dialog = await screen.findByRole('dialog');
    const input = within(dialog).getByLabelText<HTMLInputElement>(/Node Tags/i);
    expect(input.value).toBe('laptop, home');

    await fireEvent.input(input, { target: { value: 'laptop, gpu' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Save Tags' }));

    const sent = await setTagsReq;
    expect(sent).toEqual({ name: 'laptop', tags: ['laptop', 'gpu'] });
  });

  it('preserves device table rows across background refreshes with unchanged data', async () => {
    let deviceLoads = 0;

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/devices', () => {
        deviceLoads += 1;

        return HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'laptop',
              ip: '10.213.0.2',
              kind: 'mac',
              group: 'admin',
              profile: 'personal',
              tags: ['laptop', 'home'],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        });
      })
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);

    const table = await screen.findByRole('table');
    const rowBefore = within(table).getByText('laptop').closest('tr');
    expect(rowBefore).toBeTruthy();

    const initialLoads = deviceLoads;
    await appStore.refresh({ background: true });
    await tick();

    expect(deviceLoads).toBeGreaterThan(initialLoads);
    expect(screen.queryByText('Loading devices…')).toBeNull();
    expect(within(table).getByText('laptop').closest('tr')).toBe(rowBefore);
  });

  it('unlocks Rex via trust breakdown modal and locks an active lease', async () => {
    let activeLeases: {
      id: string;
      caller_device: string;
      caller_ip: string;
      caller_sub: string;
      target_device: string;
      auth_mode: string;
      trust_score: number;
      trust_tier: string;
      trust_factors: string[];
      created_at: string;
      expires_at: string;
      idle_timeout_sec: number;
      last_activity_at: string;
    }[] = [];

    let deletePath = '';

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'studio',
              ip: '10.213.0.3',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: ['desk'],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
              nebula_version: '1.9.5',
            },
          ],
        })
      ),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: activeLeases })),
      http.get('/v1/rex/trust', ({ request }) => {
        const url = new URL(request.url);
        expect(url.searchParams.get('target')).toBe('studio');

        return HttpResponse.json({
          score: 95,
          tier: 'trusted_workday',
          allowed: true,
          max_ttl_sec: 28_800,
          idle_timeout_sec: 3600,
          factors: ['+25:passkey_verified', '+20:versions_current', '+20:caller_mobile_admin'],
        });
      }),
      http.post('/v1/rex/leases', async ({ request }) => {
        const body = await request.json();
        expect(body).toEqual({ target_device: 'studio', ttl_minutes: 480 });

        const lease = {
          id: 'lease-42',
          caller_device: 'laptop',
          caller_ip: '10.213.0.2',
          caller_sub: 'owner',
          target_device: 'studio',
          auth_mode: 'passkey',
          trust_score: 95,
          trust_tier: 'trusted_workday',
          trust_factors: ['Passkey auth fresh (< 12h)'],
          created_at: '2026-12-22T01:00:00Z',
          expires_at: '2026-12-22T09:00:00Z',
          idle_timeout_sec: 3600,
          last_activity_at: '2026-12-22T01:00:00Z',
        };

        activeLeases = [lease];

        return HttpResponse.json({
          lease,
          rex_url: 'https://studio.fleet.example.com/rex?lease=lease-42',
        });
      }),
      http.delete('/v1/rex/leases/:id', ({ params }) => {
        deletePath = String(params.id);
        activeLeases = [];

        return HttpResponse.json({ ok: true });
      })
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    expect(within(table).getByText('nebula 1.9.5')).toBeTruthy();

    await fireEvent.click(within(table).getByRole('button', { name: 'Unlock Rex' }));

    const dialog = await screen.findByRole('dialog');
    expect(await within(dialog).findByText('95')).toBeTruthy();
    expect(within(dialog).getByText('Trusted Workday')).toBeTruthy();
    expect(within(dialog).getByText('passkey verified')).toBeTruthy();
    expect(within(dialog).getByText('caller mobile admin')).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Unlock Rex' }));

    expect(
      await within(dialog).findByText('https://studio.fleet.example.com/rex?lease=lease-42')
    ).toBeTruthy();
    expect(within(dialog).getByRole('button', { name: 'Copy URL' })).toBeTruthy();
    expect(within(dialog).queryByRole('link', { name: 'Open Rex' })).toBeNull();

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Done' }));

    const lockBtn = await within(table).findByRole('button', { name: 'Lock Rex' });
    expect(within(table).getByText('rex unlocked')).toBeTruthy();

    await fireEvent.click(lockBtn);

    await waitFor(() => {
      expect(deletePath).toBe('lease-42');
    });
  });

  it('renews a device certificate via POST /v1/cert/renew without revoking old cert', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'laptop',
              ip: '10.213.0.2',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    const renewReq = mockPostJson('/v1/cert/renew', {
      name: 'laptop',
      ip: '10.213.0.2',
      kind: 'mac',
      group: 'workstation',
      not_after: '2031-01-01T00:00:00Z',
    });

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'Renew Cert' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/without blocklisting/i)).toBeTruthy();

    const groupSelect = within(dialog).getByLabelText<HTMLSelectElement>(/^Group$/i);
    const options = Array.from(groupSelect.options).map((o) => o.value);
    expect(options).toEqual(['workstation', 'mobile-admin', 'mobile-watch', 'admin', 'managed']);
    expect(groupSelect.value).toBe('workstation');

    const hoursInput = within(dialog).getByLabelText<HTMLInputElement>(/Lifetime \(hours/i);
    await fireEvent.input(hoursInput, { target: { value: '720' } });

    const passInput = within(dialog).getByLabelText<HTMLInputElement>(/CA Passphrase/i);
    await fireEvent.input(passInput, { target: { value: 'secret-ca-pass' } });

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Renew Certificate' }));

    const sent = await renewReq;
    expect(sent).toEqual({
      name: 'laptop',
      group: 'workstation',
      passphrase: 'secret-ca-pass',
      hours: 720,
    });
  });

  it('shows fresh Passkey notice and disables unlock when trust is denied', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'office',
              ip: '10.213.0.4',
              kind: 'mac',
              group: 'workstation',
              profile: 'work',
              tags: [],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      ),
      http.get('/v1/rex/trust', () =>
        HttpResponse.json({
          score: 25,
          tier: 'denied',
          allowed: false,
          max_ttl_minutes: 0,
          idle_timeout_minutes: 0,
          require_prompt_login: true,
          factors: [{ label: 'Stale Passkey session', points: -30, source: 'oidc' }],
          reasons: ['Fresh Passkey verification required'],
        })
      )
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'Unlock Rex' }));

    const dialog = await screen.findByRole('dialog');
    expect(await within(dialog).findByText('Denied')).toBeTruthy();

    const loginLink = within(dialog).getByRole('link', { name: 'Confirm with Passkey' });
    expect(loginLink.getAttribute('href')).toContain('/_fleet/auth/login?prompt=login&return_to=');

    const unlockBtn = within(dialog).getByRole('button', { name: 'Unlock Rex' });
    expect(unlockBtn.hasAttribute('disabled')).toBe(true);
  });

  it('triggers fleet-wide Lock All Rex via POST /v1/rex/leases/revoke-all', async () => {
    let revokeAllCalled = false;

    let activeLeases = [
      {
        id: 'lease-all-1',
        caller_device: 'laptop',
        caller_ip: '10.213.0.2',
        caller_sub: 'owner',
        target_device: 'studio',
        auth_mode: 'bearer_token',
        trust_score: 95,
        trust_tier: 'trusted_workday',
        trust_factors: ['+25:passkey_verified'],
        created_at: '2026-12-22T01:00:00Z',
        expires_at: '2026-12-22T09:00:00Z',
        idle_timeout_sec: 3600,
        last_activity_at: '2026-12-22T01:00:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: activeLeases })),
      http.post('/v1/rex/leases/revoke-all', () => {
        revokeAllCalled = true;
        activeLeases = [];

        return HttpResponse.json({ ok: true, revoked: 1 });
      }),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          devices: [
            {
              name: 'studio',
              ip: '10.213.0.3',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2030-01-01T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ToastContainer);

    const lockAllBtn = await screen.findByRole('button', { name: 'Lock All Rex' });
    await fireEvent.click(lockAllBtn);

    await waitFor(() => {
      expect(revokeAllCalled).toBe(true);
    });
    await waitFor(() => {
      expect(screen.queryByText('rex unlocked')).toBeNull();
    });
  });

  it('renders mobile certificate and CA QR codes after renewing a mobile device', async () => {
    const certQR =
      'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAEElEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';

    const caQR =
      'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'phone',
              ip: '10.213.0.3',
              kind: 'mobile',
              group: 'admin',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-09T05:00:00Z',
              not_after: '2027-11-10T00:00:00Z',
              client_version: '-',
            },
          ],
        })
      )
    );

    const renewReq = mockPostJson('/v1/cert/renew', {
      name: 'phone',
      ip: '10.213.0.3',
      kind: 'mobile',
      group: 'mobile-admin',
      not_after: '2027-12-22T00:00:00Z',
      cert: '-----BEGIN NEBULA CERTIFICATE-----\nCERT\n-----END NEBULA CERTIFICATE-----',
      ca: '-----BEGIN NEBULA CERTIFICATE-----\nCA\n-----END NEBULA CERTIFICATE-----',
      cert_qr_data_uri: certQR,
      ca_qr_data_uri: caQR,
      lighthouse: { ip: '10.213.0.1', address: 'home.example.com:443' },
    });

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'Renew Cert' }));

    const dialog = await screen.findByRole('dialog');
    const groupSelect = within(dialog).getByLabelText<HTMLSelectElement>(/^Group$/i);
    await fireEvent.change(groupSelect, { target: { value: 'mobile-admin' } });

    const passInput = within(dialog).getByLabelText<HTMLInputElement>(/CA Passphrase/i);
    await fireEvent.input(passInput, { target: { value: 'secret-ca-pass' } });

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Renew Certificate' }));

    const sent = await renewReq;
    expect(sent).toEqual({
      name: 'phone',
      group: 'mobile-admin',
      passphrase: 'secret-ca-pass',
    });

    const certImg = await within(dialog).findByAltText('Nebula certificate QR code for phone');
    expect(certImg.getAttribute('src')).toBe(certQR);

    const caImg = within(dialog).getByAltText('Nebula CA QR code for phone');
    expect(caImg.getAttribute('src')).toBe(caQR);
  });

  it('unlocks in-browser noVNC via POST /v1/vnc/leases and locks via DELETE', async () => {
    let connectedUrl = '';
    let disconnected = false;
    let deletedId = '';

    setVncRfbFactoryForTest((_target, url) => {
      connectedUrl = url;
      const listeners = new Map<string, (ev: Event) => void>();

      const client: VncRfbClient = {
        scaleViewport: false,
        clipViewport: false,
        dragViewport: false,
        resizeSession: false,
        showDotCursor: false,
        viewOnly: false,
        addEventListener(type, listener) {
          listeners.set(type, (ev) => {
            // WARNING: Event map guarantees listener matches the registered event key.
            listener(ev as VncEventMap[typeof type]);
          });

          if (type === 'connect') {
            queueMicrotask(() => {
              listeners.get('connect')?.(new CustomEvent('connect', { detail: {} }));
            });
          }
        },
        sendCredentials() {
          connectedUrl = url;
        },
        sendKey() {
          return undefined;
        },
        sendCtrlAltDel() {
          return undefined;
        },
        clipboardPasteFrom() {
          return undefined;
        },
        focus() {
          return undefined;
        },
        blur() {
          return undefined;
        },
        disconnect() {
          disconnected = true;
        },
      };

      return client;
    });

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/vnc/leases', () =>
        HttpResponse.json({ leases: [], online_agents: ['mbpppf2'] })
      ),
      http.get('/v1/rex/trust', () =>
        HttpResponse.json({
          score: 95,
          tier: 'trusted_workday',
          allowed: true,
          max_ttl_minutes: 60,
          idle_timeout_minutes: 15,
          factors: ['+25:passkey_verified'],
        })
      ),
      http.delete('/v1/vnc/leases/:id', ({ params }) => {
        deletedId = String(params.id);

        return HttpResponse.json({ revoked: true, id: deletedId });
      }),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'mbpppf2',
              ip: '10.213.0.6',
              kind: 'mac',
              group: 'workstation',
              profile: 'work',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    const createReq = mockPostJson('/v1/vnc/leases', {
      lease: {
        id: 'vnc-ui-1',
        service: 'vnc',
        caller_device: 'laptop',
        caller_ip: '10.213.0.2',
        caller_sub: 'owner',
        target_device: 'mbpppf2',
        auth_mode: 'oidc_session',
        trust_score: 95,
        trust_tier: 'trusted_workday',
        trust_factors: ['+25:passkey_verified'],
        created_at: '2026-12-22T15:00:00Z',
        expires_at: '2026-12-22T15:30:00Z',
        idle_timeout_sec: 900,
        last_activity_at: '2026-12-22T15:00:00Z',
      },
      ws_path: '/v1/vnc/ws?lease_id=vnc-ui-1',
    });

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'VNC' }));

    const dialog = await screen.findByRole('dialog');
    const unlockBtn = await within(dialog).findByRole('button', { name: 'Unlock & Open VNC' });
    await fireEvent.click(unlockBtn);

    const sent = await createReq;
    expect(sent).toEqual({
      target_device: 'mbpppf2',
      ttl_minutes: 30,
      auth_mode: 'oidc_session',
    });

    await waitFor(() => {
      expect(connectedUrl).toContain('/v1/vnc/ws?lease_id=vnc-ui-1');
    });
    expect(await within(dialog).findByText('Connected')).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Lock' }));
    await waitFor(() => {
      expect(disconnected).toBe(true);
      expect(deletedId).toBe('vnc-ui-1');
    });
  });

  it('supports macOS ARD username+password login, mobile controls, Escape passthrough, and reconnect', async () => {
    const sentCreds: VncCredentials[] = [];
    const sentKeys: { keysym: number; code: string | null; down?: boolean }[] = [];
    const sentClipboard: string[] = [];
    const createdUrls: string[] = [];
    const clients: VncRfbClient[] = [];

    const emitterMap = new Map<
      number,
      {
        emit: <K extends keyof VncEventMap>(type: K, ev: VncEventMap[K]) => void;
      }
    >();

    setVncRfbFactoryForTest((_target, url) => {
      const idx = clients.length;
      const listeners = new Map<string, (ev: Event) => void>();

      createdUrls.push(url);
      emitterMap.set(idx, {
        emit(type, ev) {
          listeners.get(type)?.(ev);
        },
      });

      const client: VncRfbClient = {
        scaleViewport: false,
        clipViewport: false,
        dragViewport: false,
        resizeSession: false,
        showDotCursor: false,
        viewOnly: false,
        addEventListener(type, listener) {
          listeners.set(type, (ev) => {
            // WARNING: Event map guarantees listener matches the registered event key.
            listener(ev as VncEventMap[typeof type]);
          });
        },
        sendCredentials(creds) {
          sentCreds.push(creds);
        },
        sendKey(keysym, code, down) {
          sentKeys.push({ keysym, code, down });
        },
        sendCtrlAltDel() {
          return undefined;
        },
        clipboardPasteFrom(text) {
          sentClipboard.push(text);
        },
        focus() {
          return undefined;
        },
        blur() {
          return undefined;
        },
        disconnect() {
          return undefined;
        },
      };

      clients.push(client);

      return client;
    });

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/vnc/leases', () =>
        HttpResponse.json({
          leases: [
            {
              id: 'vnc-ard-1',
              service: 'vnc',
              caller_device: 'phone',
              caller_ip: '10.213.0.3',
              caller_sub: 'owner',
              target_device: 'mbp',
              auth_mode: 'oidc_session',
              trust_score: 95,
              trust_tier: 'trusted_workday',
              trust_factors: [],
              created_at: '2026-12-22T15:00:00Z',
              expires_at: '2026-12-22T15:30:00Z',
              idle_timeout_sec: 900,
              last_activity_at: '2026-12-22T15:00:00Z',
            },
          ],
          online_agents: ['mbp'],
        })
      ),
      http.get('/v1/rex/trust', () =>
        HttpResponse.json({
          score: 95,
          tier: 'trusted_workday',
          allowed: true,
          max_ttl_minutes: 60,
          idle_timeout_minutes: 15,
          factors: [],
        })
      ),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'mbp',
              ip: '10.213.0.5',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);
    render(ToastContainer);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'VNC' }));

    const dialog = await screen.findByRole('dialog');
    await waitFor(() => {
      expect(clients.length).toBe(1);
    });

    await fireEvent.keyDown(dialog, { key: 'Escape' });
    await tick();
    expect(appStore.modalOpen).toBe(true);

    emitterMap
      .get(0)
      ?.emit(
        'credentialsrequired',
        new CustomEvent('credentialsrequired', { detail: { types: ['username', 'password'] } })
      );

    const userInput = await within(dialog).findByLabelText<HTMLInputElement>(/^Username$/i);
    const passInput = within(dialog).getByLabelText<HTMLInputElement>(/^Password$/i);
    await fireEvent.input(userInput, { target: { value: 'datdo' } });
    await fireEvent.input(passInput, { target: { value: 'secret' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Sign In' }));

    expect(sentCreds[0]).toEqual({ username: 'datdo', password: 'secret' });

    emitterMap.get(0)?.emit('connect', new CustomEvent('connect', { detail: {} }));
    expect(await within(dialog).findByText('Connected')).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole('button', { name: '1:1 Pan' }));
    await tick();
    expect(clients[0]?.scaleViewport).toBe(false);
    expect(clients[0]?.clipViewport).toBe(true);
    expect(clients[0]?.dragViewport).toBe(true);

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Keys' }));
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Send Escape' }));
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Cmd' }));
    expect(sentKeys).toContainEqual({ keysym: 0xff_1b, code: 'Escape', down: undefined });
    expect(sentKeys).toContainEqual({ keysym: 0xff_eb, code: 'MetaLeft', down: true });

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Clip' }));
    const clipArea = within(dialog).getByLabelText<HTMLTextAreaElement>(/Clipboard or text/i);
    await fireEvent.input(clipArea, { target: { value: 'hi' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Send Clipboard' }));
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Type Text' }));
    expect(sentClipboard).toEqual(['hi']);
    expect(sentKeys).toContainEqual({ keysym: 'h'.codePointAt(0), code: null, down: undefined });
    expect(sentKeys).toContainEqual({ keysym: 'i'.codePointAt(0), code: null, down: undefined });

    emitterMap.get(0)?.emit(
      'securityfailure',
      new CustomEvent('securityfailure', {
        detail: { status: 1, reason: 'Authentication failed' },
      })
    );

    expect(await within(dialog).findByText(/Authentication failed/i)).toBeTruthy();
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Try Again' }));
    await waitFor(() => {
      expect(clients.length).toBe(2);
    });
    expect(createdUrls[1]).toBe(createdUrls[0]);
  });

  it('shows password-only prompt when VNCAuth only requests password', async () => {
    const sentCreds: VncCredentials[] = [];

    const emitter = new Map<string, (ev: VncEventMap['credentialsrequired']) => void>();

    setVncRfbFactoryForTest(() => ({
      scaleViewport: false,
      clipViewport: false,
      dragViewport: false,
      resizeSession: false,
      showDotCursor: false,
      viewOnly: false,
      addEventListener(type, listener) {
        if (type === 'credentialsrequired') {
          // WARNING: Narrowed to credentialsrequired listener registered in this test mock.
          emitter.set('creds', listener as (ev: VncEventMap['credentialsrequired']) => void);
        }
      },
      sendCredentials(creds) {
        sentCreds.push(creds);
      },
      sendKey() {
        return undefined;
      },
      sendCtrlAltDel() {
        return undefined;
      },
      clipboardPasteFrom() {
        return undefined;
      },
      focus() {
        return undefined;
      },
      blur() {
        return undefined;
      },
      disconnect() {
        return undefined;
      },
    }));

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/vnc/leases', () =>
        HttpResponse.json({
          leases: [
            {
              id: 'vnc-pw-1',
              service: 'vnc',
              caller_device: 'phone',
              caller_ip: '10.213.0.3',
              caller_sub: 'owner',
              target_device: 'mini',
              auth_mode: 'oidc_session',
              trust_score: 95,
              trust_tier: 'trusted_workday',
              trust_factors: [],
              created_at: '2026-12-22T15:00:00Z',
              expires_at: '2026-12-22T15:30:00Z',
              idle_timeout_sec: 900,
              last_activity_at: '2026-12-22T15:00:00Z',
            },
          ],
          online_agents: ['mini'],
        })
      ),
      http.get('/v1/rex/trust', () =>
        HttpResponse.json({
          score: 95,
          tier: 'trusted_workday',
          allowed: true,
          max_ttl_minutes: 60,
          idle_timeout_minutes: 15,
          factors: [],
        })
      ),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'mini',
              ip: '10.213.0.1',
              kind: 'lighthouse',
              group: 'lighthouse',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'VNC' }));

    const dialog = await screen.findByRole('dialog');
    await waitFor(() => {
      expect(emitter.get('creds')).toBeTruthy();
    });

    emitter.get('creds')?.(
      new CustomEvent('credentialsrequired', { detail: { types: ['password'] } })
    );

    const passInput = await within(dialog).findByLabelText<HTMLInputElement>(/^Password$/i);
    expect(within(dialog).queryByLabelText(/^Username$/i)).toBeNull();
    await fireEvent.input(passInput, { target: { value: 'vncpass' } });
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Send Password' }));

    expect(sentCreds).toEqual([{ password: 'vncpass' }]);
  });

  it('renders Remote Access Guide snippets, updates commands on device change, and switches tabs', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/vnc/leases', () => HttpResponse.json({ leases: [], online_agents: ['mbp'] })),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'mbp',
              ip: '10.213.0.5',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
            {
              name: 'mbpppf2',
              ip: '10.213.0.6',
              kind: 'mac',
              group: 'workstation',
              profile: 'work',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
            {
              name: 'phone',
              ip: '10.213.0.3',
              kind: 'mobile',
              group: 'mobile-admin',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-12-22T00:00:00Z',
              client_version: '-',
            },
            {
              name: 'oldmac',
              ip: '10.213.0.9',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-01T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              revoked_at: '2026-12-10T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);

    const heading = await screen.findByRole('heading', { name: /Remote Access Guide/i });
    const section = heading.closest('section');
    expect(section).toBeTruthy();

    if (!section) {
      return;
    }

    const picker = within(section).getByLabelText<HTMLSelectElement>('Target device for commands');
    const options = Array.from(picker.options).map((o) => o.value);
    expect(options).toEqual(['mbp', 'mbpppf2']);
    expect(within(section).getByText('vnc-agent online')).toBeTruthy();
    expect(within(section).getByText('fleet rex connect mbp')).toBeTruthy();
    expect(within(section).getByText('fleet rex connect mbp --allow-app')).toBeTruthy();

    await fireEvent.change(picker, { target: { value: 'mbpppf2' } });
    expect(within(section).getByText('vnc-agent offline')).toBeTruthy();
    expect(within(section).getByText('fleet rex connect mbpppf2')).toBeTruthy();

    await fireEvent.click(within(section).getByRole('tab', { name: 'VNC (Screen)' }));
    expect(within(section).getByText('fleet vnc connect mbpppf2')).toBeTruthy();
    expect(within(section).getByText('sudo fleet vnc harden-firewall')).toBeTruthy();

    await fireEvent.click(within(section).getByRole('tab', { name: 'SSH' }));
    expect(within(section).getByText('fleet ssh-login')).toBeTruthy();
    expect(within(section).getByText('ssh 10.213.0.6')).toBeTruthy();

    await fireEvent.click(within(section).getByRole('tab', { name: 'Setup & Checks' }));
    expect(within(section).getByText(/Remote Management overrides Screen Sharing/i)).toBeTruthy();
    expect(within(section).getByText(/kickstart -activate -configure/i)).toBeTruthy();
  });

  it('offers 30m VNC duration even on 15m break-glass trust and supports Unlock for VNC App link', async () => {
    let rfbCreated = 0;

    setVncRfbFactoryForTest(() => {
      rfbCreated += 1;

      return {
        scaleViewport: false,
        clipViewport: false,
        dragViewport: false,
        resizeSession: false,
        showDotCursor: false,
        viewOnly: false,
        addEventListener() {
          return undefined;
        },
        sendCredentials() {
          return undefined;
        },
        sendKey() {
          return undefined;
        },
        sendCtrlAltDel() {
          return undefined;
        },
        clipboardPasteFrom() {
          return undefined;
        },
        focus() {
          return undefined;
        },
        blur() {
          return undefined;
        },
        disconnect() {
          return undefined;
        },
      };
    });

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/rex/leases', () => HttpResponse.json({ leases: [] })),
      http.get('/v1/vnc/leases', () => HttpResponse.json({ leases: [], online_agents: ['mbp'] })),
      http.get('/v1/rex/trust', () =>
        HttpResponse.json({
          score: 50,
          tier: 'break_glass',
          allowed: true,
          max_ttl_minutes: 15,
          idle_timeout_minutes: 10,
          factors: [],
        })
      ),
      http.get('/v1/devices', () =>
        HttpResponse.json({
          ca_id: 'ca-test',
          devices: [
            {
              name: 'mbp',
              ip: '10.213.0.5',
              kind: 'mac',
              group: 'workstation',
              profile: 'personal',
              tags: [],
              last_seen: '2026-12-22T05:00:00Z',
              not_after: '2027-03-22T00:00:00Z',
              client_version: 'go/1234567',
            },
          ],
        })
      )
    );

    const createReq = mockPostJson('/v1/vnc/leases', {
      lease: {
        id: 'vnc-app-1',
        service: 'vnc',
        caller_device: 'ipadpro',
        caller_ip: '10.213.0.7',
        caller_sub: 'owner',
        target_device: 'mbp',
        auth_mode: 'oidc_session',
        trust_score: 50,
        trust_tier: 'break_glass',
        trust_factors: [],
        created_at: '2026-12-22T15:00:00Z',
        expires_at: '2026-12-22T15:30:00Z',
        idle_timeout_sec: 1800,
        last_activity_at: '2026-12-22T15:00:00Z',
      },
      ws_path: '/v1/vnc/ws?lease_id=vnc-app-1',
      vnc_url: 'vnc://vnc-mbp.fleet.example.com:5905',
      vnc_addr: 'vnc-mbp.fleet.example.com:5905',
      vnc_port: 5905,
    });

    window.location.hash = '#devices';
    await appStore.refresh();

    render(DevicesView);
    render(ModalHost);

    const table = await screen.findByRole('table');
    await fireEvent.click(within(table).getByRole('button', { name: 'VNC' }));

    const dialog = await screen.findByRole('dialog');

    const durationSelect =
      await within(dialog).findByLabelText<HTMLSelectElement>(/Lease Duration/i);

    const options = Array.from(durationSelect.options).map((o) => o.value);
    expect(options).toContain('30');
    expect(durationSelect.value).toBe('30');

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Unlock for VNC App' }));
    const sent = await createReq;
    expect(sent).toEqual({
      target_device: 'mbp',
      ttl_minutes: 30,
      auth_mode: 'oidc_session',
    });

    const appLink = await within(dialog).findByRole('link', { name: 'Open VNC App' });
    expect(appLink.getAttribute('href')).toBe('vnc://vnc-mbp.fleet.example.com:5905');
    expect(within(dialog).getByRole('button', { name: 'Copy Address' })).toBeTruthy();
    expect(rfbCreated).toBe(0);

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Open in Browser (noVNC)' }));
    await waitFor(() => {
      expect(rfbCreated).toBe(1);
    });
  });
});
