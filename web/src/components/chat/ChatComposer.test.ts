// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatComposer
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import {
  actionPopoverFromExecuteResponse,
  type ComposerActionPopoverState,
  type ComposerFastPathHint,
} from '../../lib/chat/composerAssist';
import {
  dispatchComposerActionFormSubmit,
  dispatchComposerFastPath,
} from '../../lib/chat/composerAssistFastPath';
import type { ComposerDraftState } from '../../lib/chat/composerMedia';
import { isObjectLike, type JsonObject } from '../../lib/decode';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ChatComposer from './ChatComposer.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  localStorage.clear();
});

interface ComposerTestHandle {
  clearAfterSend: (expected?: ComposerDraftState) => void;
  openActionPopover: (next: ComposerActionPopoverState) => void;
}

function isComposerTestHandle(val: unknown): val is ComposerTestHandle {
  return isObjectLike(val) && 'clearAfterSend' in val && 'openActionPopover' in val;
}

function renderComposerWithFastPath(opts: { focusedTopicId?: string; sent: ComposerDraftState[] }) {
  const focusedTopicId = opts.focusedTopicId ?? '';
  let composerApi: ComposerTestHandle | null = null;

  const rendered = render(ChatComposer, {
    props: {
      activeChannel: 'general',
      focusedTopicId,
      onSend: (draft: ComposerDraftState) => {
        opts.sent.push(draft);
      },
      onRunFastPath: async (draft: ComposerDraftState, fp: ComposerFastPathHint) => {
        await dispatchComposerFastPath(fp, {
          channel: 'general',
          focusedTopicId,
          isComposer: true,
          text: draft.rawText,
          replyTarget: draft.replyTarget,
          draft,
          clearComposerAfterSend: () => composerApi?.clearAfterSend(draft),
          tryHandleSlashCommand: () => Promise.resolve(false),
          onLoadChannelData: () => Promise.resolve(),
          onOpenActionPopover: (res, d, hint) => {
            const pop = actionPopoverFromExecuteResponse(res, d, hint);

            if (pop) {
              composerApi?.openActionPopover(pop);
            }
          },
          onToast: () => undefined,
        });
      },
      onExecuteActionForm: (popover: ComposerActionPopoverState, data: JsonObject) =>
        dispatchComposerActionFormSubmit(popover, data, {
          channel: 'general',
          focusedTopicId,
          isComposer: true,
          text: popover.draft.rawText,
          replyTarget: popover.draft.replyTarget,
          draft: popover.draft,
          clearComposerAfterSend: () => composerApi?.clearAfterSend(popover.draft),
          tryHandleSlashCommand: () => Promise.resolve(false),
          onLoadChannelData: () => Promise.resolve(),
          onToast: () => undefined,
        }),
    },
  });

  const rawComp: unknown = rendered.component;

  if (isComposerTestHandle(rawComp)) {
    composerApi = rawComp;
  }

  return rendered;
}

describe('ChatComposer steering controls', () => {
  it('renders Steer and Queue when canSteerActiveRun is true and passes deliveryMode', async () => {
    const sent: ComposerDraftState[] = [];

    render(ChatComposer, {
      props: {
        activeChannel: 'general',
        focusedTopicId: 'top-steer',
        hasActiveRun: true,
        canSteerActiveRun: true,
        onSend: (draft: ComposerDraftState) => {
          sent.push(draft);
        },
        onCancelRun: () => undefined,
      },
    });

    const textarea = await screen.findByPlaceholderText('Steer active run…');
    expect(await screen.findByRole('button', { name: 'Cancel active run' })).toBeTruthy();

    await fireEvent.input(textarea, { target: { value: 'check errors only' } });

    const steerBtn = await screen.findByRole('button', { name: 'Steer active run' });
    await fireEvent.click(steerBtn);

    const queueBtn = await screen.findByRole('button', { name: 'Queue message' });
    await fireEvent.click(queueBtn);

    expect(sent).toHaveLength(2);
    expect(sent[0]?.deliveryMode).toBe('steer');
    expect(sent[0]?.rawText).toBe('check errors only');
    expect(sent[1]?.deliveryMode).toBe('queue');
    expect(sent[1]?.rawText).toBe('check errors only');
  });

  it('shows debounced topic verification, model tier, fast-path, nudges, and adaptive delivery', async () => {
    testServer.use(
      http.post('/v1/assistant/composer/assist', () =>
        HttpResponse.json({
          enabled: true,
          topic: {
            mode: 'existing',
            topic_id: 'top-auth',
            topic_slug: 'auth-cleanup',
            topic_title: 'Auth Cleanup',
            confidence: 0.92,
          },
          model_tier: {
            frontier_prob: 0.87,
            recommended_tier: 'frontier',
            gate_prob: 0.8,
            frontier_model: 'openai/gpt-6.2-sol',
            balanced_model: 'anthropic/claude-haiku-5.5',
          },
          delivery: { mode: 'cancel_replace', confidence: 0.9 },
          fast_path: {
            kind: 'spawn_session',
            confidence: 0.93,
            auto_execute: true,
            label: 'Spawn codex on laptop',
            device: 'laptop',
            harness: 'codex',
          },
          nudges: [
            { kind: 'file_missing', label: 'Attach file', confidence: 0.82 },
            { kind: 'needs_vault_grant', label: 'Grant Vault 30m', confidence: 0.83 },
            { kind: 'needs_sandbox', label: 'Sandbox: Force', confidence: 0.84 },
            {
              kind: 'wrong_channel',
              label: 'Switch to #work',
              target_channel: 'work',
              confidence: 0.88,
            },
          ],
        })
      )
    );

    const sent: ComposerDraftState[] = [];
    const fastRuns: ComposerFastPathHint[] = [];
    const switched: string[] = [];
    let grants = 0;

    render(ChatComposer, {
      props: {
        activeChannel: 'general',
        focusedTopicId: '',
        sandboxEnabled: true,
        hasActiveRun: true,
        canSteerActiveRun: true,
        channelTopics: [
          {
            id: 'top-auth',
            channel_id: 'general',
            slug: 'auth-cleanup',
            title: 'Auth Cleanup',
            status: 'ongoing',
          },
        ],
        onSend: (draft: ComposerDraftState) => {
          sent.push(draft);
        },
        onRunFastPath: (_draft: ComposerDraftState, fp: ComposerFastPathHint) => {
          fastRuns.push(fp);
        },
        onSwitchChannel: (ch: string) => {
          switched.push(ch);
        },
        onQuickGrant: () => {
          grants += 1;
        },
        onCancelRun: () => undefined,
      },
    });

    const textarea = await screen.findByPlaceholderText('Steer active run…');
    await fireEvent.input(textarea, {
      target: { value: 'stop and spawn codex on laptop for sk-proj-secretkeyvalue12345678' },
    });

    expect(await screen.findByText('→')).toBeTruthy();
    expect(await screen.findByText('$auth-cleanup')).toBeTruthy();
    expect(await screen.findByText('Spawn codex on laptop')).toBeTruthy();
    expect(await screen.findByText('Frontier ↑')).toBeTruthy();
    expect(await screen.findByText('Attach file')).toBeTruthy();
    expect(await screen.findByText('Grant Vault 30m')).toBeTruthy();
    expect(await screen.findByText('Sandbox: Force')).toBeTruthy();
    expect(await screen.findByText('Switch to #work')).toBeTruthy();
    expect(await screen.findByText('Check secret or token')).toBeTruthy();
    expect(await screen.findByRole('button', { name: 'Stop active run and send' })).toBeTruthy();

    await fireEvent.click(screen.getByText('Grant Vault 30m'));
    expect(grants).toBe(1);

    await fireEvent.click(screen.getByText('Sandbox: Force'));
    await fireEvent.click(screen.getByText('Frontier ↑'));
    expect(await screen.findByText('Balanced · Frontier?')).toBeTruthy();

    await fireEvent.click(screen.getByText('$auth-cleanup'));
    await fireEvent.click(await screen.findByText('+ New topic'));
    expect(await screen.findByText('pinned')).toBeTruthy();

    await fireEvent.keyDown(textarea, { key: 'Tab' });
    await waitFor(() => expect(fastRuns).toHaveLength(1));
    expect(fastRuns[0]?.kind).toBe('spawn_session');

    await fireEvent.input(textarea, {
      target: { value: 'switch channel test prompt' },
    });
    expect(await screen.findByText('Switch to #work')).toBeTruthy();
    await fireEvent.click(screen.getByText('Switch to #work'));
    expect(switched).toEqual(['work']);

    await fireEvent.input(textarea, {
      target: { value: 'run normal chat after dismissing fastpath' },
    });
    expect(await screen.findByText('Spawn codex on laptop')).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Use normal chat instead' }));
    expect(screen.queryByText('Spawn codex on laptop')).toBeNull();

    await fireEvent.click(screen.getByText('$auth-cleanup'));
    await fireEvent.click(await screen.findByText('+ New topic'));

    await fireEvent.click(screen.getByRole('button', { name: 'Queue message' }));
    expect(sent.pop()?.assist?.cancelBeforeSend).toBe(false);
    await fireEvent.click(await screen.findByRole('button', { name: 'Stop active run and send' }));
    expect(sent).toHaveLength(1);
    expect(sent[0]?.assist?.fastPath).toBeUndefined();
    expect(sent[0]?.assist?.cancelBeforeSend).toBe(true);
    expect(sent[0]?.assist?.forceNewTopic).toBe(true);
  });

  it('locks the draft and rejects repeated shortcuts until a pending send settles', async () => {
    let finish: () => void = () => undefined;

    const pending = new Promise<void>((resolve) => {
      finish = resolve;
    });

    let sends = 0;

    render(ChatComposer, {
      props: {
        hasActiveRun: true,
        canSteerActiveRun: true,
        onCancelRun: () => undefined,
        onSend: () => {
          sends += 1;

          return pending;
        },
      },
    });

    const textarea = screen.getByRole('textbox');
    await fireEvent.input(textarea, { target: { value: 'test' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Steer active run' }));
    expect(textarea.hasAttribute('readonly')).toBe(true);
    expect(screen.getByRole('button', { name: 'Sending…' }).matches(':disabled')).toBe(true);
    expect(screen.getByRole('button', { name: 'Attachments and tools' }).matches(':disabled')).toBe(
      true
    );
    expect(screen.queryByRole('button', { name: 'Queue message' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Cancel active run' })).toBeNull();
    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    expect(sends).toBe(1);

    finish();
    await screen.findByRole('button', { name: 'Queue message' });
    expect(textarea.hasAttribute('readonly')).toBe(false);
  });

  it('sends immediately without blocking before debounced assist completes', async () => {
    let assistFired = 0;

    testServer.use(
      http.post('/v1/assistant/composer/assist', () => {
        assistFired += 1;

        return HttpResponse.json({ enabled: true });
      })
    );

    const sent: ComposerDraftState[] = [];

    render(ChatComposer, {
      props: {
        activeChannel: 'general',
        onSend: (draft: ComposerDraftState) => {
          sent.push(draft);
        },
      },
    });

    const textarea = await screen.findByPlaceholderText('Message assistant…');
    await fireEvent.input(textarea, { target: { value: 'fast immediate send test' } });
    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });

    expect(sent).toHaveLength(1);
    expect(sent[0]?.rawText).toBe('fast immediate send test');
    expect(assistFired).toBe(0);
  });

  it('executes settled complete action directly without opening popover or waking assistant', async () => {
    const executeReqs: unknown[] = [];
    const sent: ComposerDraftState[] = [];

    testServer.use(
      http.post('/v1/assistant/composer/assist', () =>
        HttpResponse.json({
          enabled: true,
          fast_path: {
            kind: 'slash_done',
            action_id: 'slash_done',
            target_kind: 'builtin',
            execution_policy: 'auto',
            has_form: true,
            auto_execute: true,
            confidence: 0.94,
            label: 'Close topic',
          },
        })
      ),
      http.post('/v1/assistant/composer/actions/execute', async ({ request }) => {
        executeReqs.push(await request.json());

        return HttpResponse.json({
          handled: true,
          status: 'executed',
          action_id: 'slash_done',
          toast_only: true,
          summary: 'Closed topic `$auth-fix`.',
        });
      })
    );

    renderComposerWithFastPath({ focusedTopicId: 'top-auth', sent });

    const textarea = await screen.findByPlaceholderText('Message assistant…');
    await fireEvent.input(textarea, { target: { value: 'close this topic now' } });
    expect(await screen.findByText('Close topic')).toBeTruthy();

    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    await waitFor(() => expect(executeReqs).toHaveLength(1));

    expect(executeReqs[0]).toMatchObject({ action_id: 'slash_done' });
    expect(sent).toHaveLength(0);
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('opens generative A2UI popover on needs_input, Form chip, and falls back on Ask assistant instead', async () => {
    const executeReqs: unknown[] = [];
    const prepareReqs: unknown[] = [];
    const sent: ComposerDraftState[] = [];

    const reminderSurface = {
      kind: 'a2ui',
      data: {
        root: 'card',
        dataModel: { title: 'buy eggs', preset: '' },
        components: [
          { id: 'card', component: 'Card', child: 'col' },
          { id: 'col', component: 'Column', children: ['title_field', 'preset_pick', 'btn'] },
          {
            id: 'title_field',
            component: 'TextField',
            label: 'Remind me to',
            value: { path: '/title' },
          },
          {
            id: 'preset_pick',
            component: 'ChoicePicker',
            label: 'Quick time',
            value: { path: '/preset' },
            options: [
              { label: 'In 30m', value: '30m' },
              { label: 'In 1h', value: '1h' },
            ],
          },
          {
            id: 'btn',
            component: 'Button',
            label: 'Set Reminder',
            variant: 'primary',
            action: {
              event: {
                name: 'submit_action',
                context: { title: { path: '/title' }, preset: { path: '/preset' } },
              },
            },
          },
        ],
      },
    };

    testServer.use(
      http.post('/v1/assistant/composer/assist', () =>
        HttpResponse.json({
          enabled: true,
          fast_path: {
            kind: 'reminder_create',
            action_id: 'reminder_create',
            target_kind: 'builtin',
            execution_policy: 'auto',
            has_form: true,
            auto_execute: true,
            confidence: 0.94,
            label: 'Create reminder',
          },
        })
      ),
      http.post('/v1/assistant/composer/actions/prepare', async ({ request }) => {
        prepareReqs.push(await request.json());

        return HttpResponse.json({
          action_id: 'reminder_create',
          label: 'Create reminder',
          execution_policy: 'auto',
          target_kind: 'builtin',
          args: { title: 'buy eggs' },
          missing_fields: ['fire_at'],
          ready: false,
          requires_confirm: false,
          ui_surface: reminderSurface,
        });
      }),
      http.post('/v1/assistant/composer/actions/execute', async ({ request }) => {
        const body = await request.json();
        executeReqs.push(body);

        if (JSON.stringify(body).includes('"confirmed":true')) {
          return HttpResponse.json({
            handled: true,
            status: 'executed',
            action_id: 'reminder_create',
            summary: 'Reminder set: "buy eggs".',
          });
        }

        return HttpResponse.json({
          handled: false,
          status: 'needs_input',
          action_id: 'reminder_create',
          label: 'Create reminder',
          reason: 'Missing required input: fire_at',
          args: { title: 'buy eggs' },
          missing_fields: ['fire_at'],
          ui_surface: reminderSurface,
        });
      })
    );

    renderComposerWithFastPath({ sent });

    const textarea = await screen.findByPlaceholderText('Message assistant…');
    await fireEvent.input(textarea, { target: { value: 'remind me to buy eggs' } });
    expect(await screen.findByText('Create reminder')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Open action form' }));
    await waitFor(() => expect(prepareReqs).toHaveLength(1));
    expect(await screen.findByRole('dialog', { name: 'Create reminder' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Close action form' }));
    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    await waitFor(() => expect(executeReqs).toHaveLength(1));
    expect(await screen.findByRole('dialog', { name: 'Create reminder' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'In 30m' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Set Reminder' }));
    await waitFor(() => expect(executeReqs).toHaveLength(2));
    expect(executeReqs[1]).toMatchObject({ skip_extract: true, confirmed: true });
    expect(sent).toHaveLength(0);
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());

    await fireEvent.input(textarea, { target: { value: 'remind me to buy eggs' } });
    expect(await screen.findByText('Create reminder')).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Open action form' }));
    expect(await screen.findByRole('dialog', { name: 'Create reminder' })).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Ask assistant instead' }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.assist?.fastPath).toBeUndefined();
  });

  it('prevents double-submit during prepare/execute and clears stale fastPath when editing before settle', async () => {
    let finishPrepare: () => void = () => undefined;
    let finishExecute: () => void = () => undefined;
    let prepareCalls = 0;
    let executeCalls = 0;
    let assistCalls = 0;
    const sent: ComposerDraftState[] = [];

    testServer.use(
      http.post('/v1/assistant/composer/assist', () => {
        assistCalls += 1;

        return HttpResponse.json({
          enabled: true,
          fast_path: {
            kind: 'slash_done',
            action_id: 'slash_done',
            target_kind: 'builtin',
            execution_policy: 'auto',
            has_form: true,
            auto_execute: true,
            confidence: 0.94,
            label: 'Close topic',
          },
        });
      }),
      http.post('/v1/assistant/composer/actions/prepare', async () => {
        prepareCalls += 1;
        await new Promise<void>((resolve) => {
          finishPrepare = resolve;
        });

        return HttpResponse.json({
          action_id: 'slash_done',
          label: 'Close topic',
          execution_policy: 'auto',
          target_kind: 'builtin',
          args: {},
          ready: true,
          requires_confirm: false,
          ui_surface: {
            kind: 'a2ui',
            data: { root: 'c', components: [{ id: 'c', component: 'Text', text: 'Close?' }] },
          },
        });
      }),
      http.post('/v1/assistant/composer/actions/execute', async () => {
        executeCalls += 1;
        await new Promise<void>((resolve) => {
          finishExecute = resolve;
        });

        return HttpResponse.json({
          handled: true,
          status: 'executed',
          action_id: 'slash_done',
          toast_only: true,
          summary: 'Closed topic.',
        });
      })
    );

    renderComposerWithFastPath({ focusedTopicId: 'top-1', sent });

    const textarea = await screen.findByPlaceholderText('Message assistant…');
    await fireEvent.input(textarea, { target: { value: 'close this topic' } });
    expect(await screen.findByText('Close topic')).toBeTruthy();

    const formBtn = screen.getByRole('button', { name: 'Open action form' });
    await fireEvent.click(formBtn);
    await fireEvent.click(formBtn);
    expect(prepareCalls).toBe(1);
    expect(screen.getByRole('button', { name: 'Preparing…' }).matches(':disabled')).toBe(true);
    finishPrepare();
    expect(await screen.findByRole('dialog', { name: 'Close topic' })).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: 'Close action form' }));

    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    expect(executeCalls).toBe(1);
    expect(screen.getByRole('button', { name: 'Running…' }).matches(':disabled')).toBe(true);
    finishExecute();
    await screen.findByRole('button', { name: 'Send message' });

    await fireEvent.input(textarea, { target: { value: 'close this topic' } });
    expect(await screen.findByText('Close topic')).toBeTruthy();
    const callsBeforeEdit = assistCalls;
    await fireEvent.input(textarea, {
      target: { value: 'actually explain why this topic failed' },
    });
    await fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true });
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.assist?.fastPath).toBeUndefined();
    expect(assistCalls).toBe(callsBeforeEdit);
  });
});
