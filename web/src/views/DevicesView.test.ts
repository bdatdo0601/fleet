// oxlint-disable landmines/colocated-tests -- test targets src/views/DevicesView.svelte
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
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
});

describe('DevicesView', () => {
  it('renders device tags and updates tags via SetTagsModal', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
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
});
