import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { mockMethodJson, setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import ChatPermissionsModal from './ChatPermissionsModal.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('ChatPermissionsModal HITL scorecard', () => {
  it('loads and updates HITL Trust Scorecard thresholds in Boundary & Grants', async () => {
    testServer.use(
      http.get('/v1/assistant/permissions', () =>
        HttpResponse.json({
          assistant_user: 'fleet-assistant',
          untrusted_allow_network: false,
          observed_events: [],
          owner_policy: { event_trust: [] },
          path_statuses: [],
          active_grants: [],
        })
      ),
      http.get('/v1/assistant/hitl', () =>
        HttpResponse.json({
          hitl: {
            default_grant_duration: 'ttl_30m',
            scorecard: { auto_min: 80, ask_below: 20, allow_scored_host_auto: false },
          },
          auto_approve: true,
        })
      )
    );

    render(ToastContainer);
    render(ChatPermissionsModal, { props: { initialTab: 'boundary' } });

    await screen.findByText('HITL Trust Scorecard');

    const autoMinInput = screen.getByLabelText('Auto-approve >= (1–100)');
    await fireEvent.input(autoMinInput, { target: { value: '85' } });

    const hostToggle = screen.getByLabelText(/Allow direct-chat host actions/);
    await fireEvent.click(hostToggle);

    const hitlPutPromise = mockMethodJson('put', '/v1/assistant/hitl', {
      hitl: {
        scorecard: { auto_min: 85, ask_below: 20, allow_scored_host_auto: true },
      },
      changes: ['hitl.scorecard.auto_min', 'hitl.scorecard.allow_scored_host_auto'],
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Save Scorecard' }));
    expect(await hitlPutPromise).toEqual({
      scorecard: { auto_min: 85, ask_below: 20, allow_scored_host_auto: true },
    });

    await screen.findByText('HITL scorecard updated');
  });
});

describe('ChatPermissionsModal owner host exec', () => {
  it('shows owner_host_exec and toggles it through the Permissions API', async () => {
    testServer.use(
      http.get('/v1/assistant/permissions', () =>
        HttpResponse.json({
          assistant_user: 'fleet-assistant',
          untrusted_allow_network: false,
          owner_host_exec: true,
          observed_events: [],
          owner_policy: { event_trust: [] },
          path_statuses: [],
          active_grants: [],
        })
      ),
      http.get('/v1/assistant/hitl', () =>
        HttpResponse.json({
          hitl: { scorecard: { auto_min: 80, ask_below: 20 } },
          auto_approve: true,
        })
      )
    );

    render(ToastContainer);
    render(ChatPermissionsModal, { props: { initialTab: 'boundary' } });

    const toggle = await screen.findByLabelText(/Owner Host Exec/);
    expect(toggle).toBeInstanceOf(HTMLInputElement);
    expect(toggle).toHaveProperty('checked', true);

    const putPromise = mockMethodJson('put', '/v1/assistant/permissions/owner-host-exec', {
      ok: true,
      owner_host_exec: false,
    });

    await fireEvent.click(toggle);
    expect(await putPromise).toEqual({ allow: false });

    await screen.findByText('Owner host exec disabled');
  });
});
