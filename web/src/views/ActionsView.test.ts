// oxlint-disable landmines/colocated-tests -- test targets ActionsView and ActionEditorModal/ActionTestModal via AgentView
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import { getStringProp, readJsonObject, toJsonValue } from '../lib/decode';
import { appStore } from '../lib/stores/app.svelte';
import { buildOverviewPayload, setupFleetTestServer, testServer } from '../test-server.test-utils';
import ActionsView from './ActionsView.svelte';
import AgentView from './AgentView.svelte';

setupFleetTestServer();

function resetModalAndHash() {
  while (appStore.modalOpen) {
    appStore.closeModal();
  }

  for (const item of appStore.toasts) {
    appStore.dismissToast(item.id);
  }
}

function buildInitialActions() {
  return [
    {
      id: 'remind_me',
      source: 'builtin',
      enabled: true,
      label: 'Set reminder',
      description: 'Schedule a reminder notification',
      trigger: 'User asks to be reminded about a task',
      examples: ['remind me to buy eggs'],
      target_kind: 'builtin',
      target_ref: 'reminder_create',
      execution_policy: 'auto',
      transcript_mode: 'silent_toast',
      input_schema: {
        type: 'object',
        properties: { title: { type: 'string', title: 'Remind me to' } },
      },
    },
    {
      id: 'plugin.dd.mute',
      source: 'plugin',
      plugin_name: 'datadog',
      enabled: true,
      label: 'Mute monitor',
      description: 'Silence a noisy Datadog alert',
      trigger: 'User asks to mute a Datadog monitor',
      examples: ['mute api monitor'],
      target_kind: 'mcp',
      target_ref: 'mcp.datadog.mute_monitor',
      execution_policy: 'confirm',
      transcript_mode: 'compact_log',
    },
    {
      id: 'custom.nav_logs',
      source: 'custom',
      enabled: true,
      label: 'Open service logs',
      description: 'Navigate to telemetry logs view',
      trigger: 'User asks to view telemetry logs',
      examples: ['open api logs'],
      target_kind: 'client',
      target_ref: 'navigate',
      execution_policy: 'auto',
      transcript_mode: 'silent_toast',
    },
  ];
}

afterEach(() => {
  resetModalAndHash();
  cleanup();
  window.location.hash = '';
});

describe('ActionsView & Agent Action Library workflows', () => {
  it('renders under Agent next to Skills and Memory, filters sources, and toggles enabled state', async () => {
    const store = buildInitialActions();
    const patchCalls: { id: string; enabled: boolean }[] = [];

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/assistant/composer/actions', () =>
        HttpResponse.json({
          actions: store,
          decision_model: 'qwen/jev',
          extraction_model: 'qwen/clairic',
        })
      ),
      http.patch('/v1/assistant/composer/actions/:id', async ({ params, request }) => {
        const body = readJsonObject(toJsonValue(await request.json()));
        const enabled = Boolean(body?.enabled);
        const id = String(params.id);

        patchCalls.push({ id, enabled });

        const target = store.find((item) => item.id === id);

        if (!target) {
          return HttpResponse.json({ error: 'not found' }, { status: 404 });
        }

        target.enabled = enabled;

        return HttpResponse.json({ action: target });
      })
    );

    window.location.hash = '#agent/actions';
    await appStore.refresh();

    render(AgentView);
    render(ModalHost);

    await screen.findByText('Set reminder');
    expect(screen.getByRole('button', { name: /^Skills/i })).toBeTruthy();
    expect(screen.getByRole('button', { name: /^Memory/i })).toBeTruthy();
    expect(screen.getByRole('button', { name: /^Actions$/i })).toBeTruthy();
    expect(screen.getByText('Stage 1: qwen/jev')).toBeTruthy();
    expect(screen.getByText('Stage 2: qwen/clairic')).toBeTruthy();
    expect(screen.getByText('Mute monitor')).toBeTruthy();
    expect(screen.getByText('Open service logs')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /Plugins/i }));
    expect(screen.queryByText('Set reminder')).toBeNull();
    expect(screen.getByText('Mute monitor')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /All/i }));
    await screen.findByText('Set reminder');

    const searchInput = screen.getByLabelText('Filter actions');

    await fireEvent.input(searchInput, { target: { value: 'telemetry' } });
    expect(screen.getByText('Open service logs')).toBeTruthy();
    expect(screen.queryByText('Set reminder')).toBeNull();

    await fireEvent.input(searchInput, { target: { value: '' } });

    const reminderCard = screen.getByText('Set reminder').closest('article');

    if (!reminderCard) {
      throw new Error('reminder card missing');
    }

    expect(within(reminderCard).queryByRole('button', { name: 'Delete' })).toBeNull();

    await fireEvent.click(within(reminderCard).getByRole('button', { name: 'Disable' }));

    await waitFor(() => {
      expect(patchCalls).toEqual([{ id: 'remind_me', enabled: false }]);
    });

    await within(reminderCard).findByRole('button', { name: 'Enable' });
    expect(within(reminderCard).getByText('Disabled')).toBeTruthy();
  });

  it('creates, edits, and deletes custom actions via ActionEditorModal and confirm dialog', async () => {
    let store = buildInitialActions();
    const putBodies: { id: string; label: string; trigger: string; targetRef: string }[] = [];
    const deletedIds: string[] = [];

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/assistant/composer/actions', () =>
        HttpResponse.json({
          actions: store,
          decision_model: 'qwen/jev',
          extraction_model: 'qwen/clairic',
        })
      ),
      http.put('/v1/assistant/composer/actions/:id', async ({ params, request }) => {
        const body = readJsonObject(toJsonValue(await request.json()));
        const id = String(params.id);
        const label = getStringProp(body, 'label');
        const trigger = getStringProp(body, 'trigger');
        const targetKind = getStringProp(body, 'target_kind', 'mcp');
        const targetRef = getStringProp(body, 'target_ref');

        putBodies.push({ id, label, trigger, targetRef });

        const saved = {
          id,
          source: 'custom',
          enabled: true,
          label,
          description: getStringProp(body, 'description'),
          trigger,
          examples: ['log 16oz water'],
          target_kind: targetKind,
          target_ref: targetRef,
          execution_policy: getStringProp(body, 'execution_policy', 'confirm'),
          transcript_mode: getStringProp(body, 'transcript_mode', 'compact_log'),
        };

        const idx = store.findIndex((item) => item.id === id);

        if (idx >= 0) {
          store = store.map((item) => (item.id === id ? saved : item));
        } else {
          store = [...store, saved];
        }

        return HttpResponse.json({ action: saved });
      }),
      http.delete('/v1/assistant/composer/actions/:id', ({ params }) => {
        const id = String(params.id);

        deletedIds.push(id);
        store = store.filter((item) => item.id !== id);

        return HttpResponse.json({ ok: true });
      })
    );

    window.location.hash = '#actions';
    await appStore.refresh();

    render(ActionsView);
    render(ModalHost);

    await screen.findByText('Open service logs');

    await fireEvent.click(screen.getByRole('button', { name: 'New Action' }));

    const dialog = await screen.findByRole('dialog');

    await fireEvent.input(within(dialog).getByLabelText('Action ID'), {
      target: { value: 'custom.log_water' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Chip Label'), {
      target: { value: 'Log water' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Intent Trigger'), {
      target: { value: 'User logs water intake' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Target Ref'), {
      target: { value: 'mcp.health.log_water' },
    });

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Create Action' }));

    await waitFor(() => {
      expect(putBodies).toHaveLength(1);
    });
    expect(putBodies[0]).toEqual({
      id: 'custom.log_water',
      label: 'Log water',
      trigger: 'User logs water intake',
      targetRef: 'mcp.health.log_water',
    });

    await screen.findByText('Log water');

    const waterCard = screen.getByText('Log water').closest('article');

    if (!waterCard) {
      throw new Error('water card missing');
    }

    await fireEvent.click(within(waterCard).getByRole('button', { name: 'Edit' }));

    const editDialog = await screen.findByRole('dialog');

    await fireEvent.input(within(editDialog).getByLabelText('Chip Label'), {
      target: { value: 'Log hydration' },
    });
    await fireEvent.click(within(editDialog).getByRole('button', { name: 'Save Action' }));

    await screen.findByText('Log hydration');

    const hydrationCard = screen.getByText('Log hydration').closest('article');

    if (!hydrationCard) {
      throw new Error('hydration card missing');
    }

    await fireEvent.click(within(hydrationCard).getByRole('button', { name: 'Delete' }));

    const confirmDialog = await screen.findByRole('dialog');

    await screen.findByText('Delete Action?');
    await fireEvent.click(within(confirmDialog).getByRole('button', { name: 'Delete' }));

    await waitFor(() => {
      expect(deletedIds).toEqual(['custom.log_water']);
      expect(screen.queryByText('Log hydration')).toBeNull();
    });
  });

  it('runs Stage 1+2 dry-run test, previews A2UI form submit without execute, and clones action', async () => {
    const store = buildInitialActions();
    let executeHits = 0;

    const previewSurface = {
      kind: 'a2ui',
      data: {
        root: 'card',
        dataModel: { title: 'buy eggs' },
        components: [
          { id: 'card', component: 'Card', child: 'col' },
          { id: 'col', component: 'Column', children: ['title_field', 'btn'] },
          {
            id: 'title_field',
            component: 'TextField',
            label: 'Remind me to',
            value: { path: '/title' },
          },
          {
            id: 'btn',
            component: 'Button',
            label: 'Set Reminder',
            variant: 'primary',
            action: {
              event: {
                name: 'submit_action',
                context: { title: { path: '/title' } },
              },
            },
          },
        ],
      },
    };

    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/assistant/composer/actions', () =>
        HttpResponse.json({
          actions: store,
          decision_model: 'qwen/jev',
          extraction_model: 'qwen/clairic',
        })
      ),
      http.post('/v1/assistant/composer/actions/:id/test', ({ params }) =>
        HttpResponse.json({
          action_id: String(params.id),
          all_passed: true,
          cases: [
            {
              utterance: 'remind me to buy eggs',
              retrieved_top: true,
              matched_action_id: String(params.id),
              matched_confidence: 0.96,
              stage1_passed: true,
              extracted_args: { title: 'buy eggs' },
              missing_fields: [],
              validation_errors: [],
              ui_compiled: true,
            },
          ],
        })
      ),
      http.post('/v1/assistant/composer/actions/prepare', () =>
        HttpResponse.json({
          action_id: 'remind_me',
          label: 'Set reminder',
          execution_policy: 'auto',
          target_kind: 'builtin',
          args: { title: 'buy eggs' },
          ready: false,
          requires_confirm: false,
          missing_fields: ['fire_at'],
          ui_surface: previewSurface,
        })
      ),
      http.post('/v1/assistant/composer/actions/execute', () => {
        executeHits += 1;

        return HttpResponse.json({ handled: true, status: 'executed' });
      })
    );

    window.location.hash = '#actions';
    await appStore.refresh();

    render(ActionsView);
    render(ModalHost);

    const card = (await screen.findByText('Set reminder')).closest('article');

    if (!card) {
      throw new Error('reminder card missing');
    }

    await fireEvent.click(within(card).getByRole('button', { name: 'Test' }));

    const dialog = await screen.findByRole('dialog');

    await within(dialog).findByText('Inspect & Test: Set reminder');
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Run Dry-Run Test' }));

    await within(dialog).findByText('Jev Match (96%)');
    expect(within(dialog).getByText('UI OK')).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole('tab', { name: 'Form Preview' }));
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Preview Form' }));

    const submitPreviewBtn = await within(dialog).findByRole('button', { name: 'Set Reminder' });

    await fireEvent.click(submitPreviewBtn);
    await within(dialog).findByText(/Captured form payload \(dry-run preview\)/i);
    expect(executeHits).toBe(0);

    await fireEvent.click(within(dialog).getByRole('tab', { name: 'Definition' }));
    await within(dialog).findByText('builtin:reminder_create');

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Clone as Custom' }));

    const cloneDialog = await screen.findByRole('dialog');

    await within(cloneDialog).findByText('Clone Action: Set reminder');

    const idInput = within(cloneDialog).getByLabelText('Action ID');
    const labelInput = within(cloneDialog).getByLabelText('Chip Label');

    if (!(idInput instanceof HTMLInputElement && labelInput instanceof HTMLInputElement)) {
      throw new Error('Expected HTMLInputElement in clone dialog');
    }

    expect(idInput.value).toBe('custom.remind_me_copy');
    expect(labelInput.value).toBe('Set reminder (Copy)');
  });
});
