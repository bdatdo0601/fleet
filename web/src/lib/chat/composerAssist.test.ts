import { HttpResponse, http } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import {
  getObjectProp,
  getStringProp,
  type JsonObject,
  readJsonObject,
  toJsonValue,
} from '../decode';
import type { ChatMessage } from '../types';
import {
  applyAssistToPayload,
  type ComposerAssistScheduleInput,
  type ComposerAssistState,
  createComposerAssistController,
  createInitialAssistState,
  executeComposerAction,
  hasLikelySecretText,
  prepareComposerAction,
  resolveEffectiveDeliveryMode,
} from './composerAssist';
import {
  dispatchComposerActionFormSubmit,
  dispatchComposerFastPath,
} from './composerAssistFastPath';
import { prepareActionPopoverState } from './composerSubmitHelpers';

setupFleetTestServer();

function makeScheduleInput(draft: string, overrides: Partial<ComposerAssistScheduleInput> = {}) {
  const base: ComposerAssistScheduleInput = {
    channel: 'general',
    draft,
    focusedTopicId: '',
    replyToId: 0,
    pendingFileCount: 0,
    pendingFileNames: [],
    hasActiveRun: false,
    canSteerActiveRun: false,
    activeRunHeadline: '',
    selectedModel: '',
    sandboxMode: 'auto',
    locationActive: false,
    hasVaultGrant: false,
    isEventsFeed: false,
    ...overrides,
  };

  return base;
}

describe('composerAssist controller and helpers', () => {
  it('detects likely secret patterns synchronously', () => {
    expect(hasLikelySecretText('hello world')).toBe(false);
    expect(hasLikelySecretText('use key sk-proj-abcdefghijklmnopqrstuvwxyz1234')).toBe(true);
    expect(hasLikelySecretText('token ghp_1234567890abcdefghij1234567890')).toBe(true);
    expect(hasLikelySecretText('-----BEGIN RSA PRIVATE KEY-----\nabc')).toBe(true);
  });

  it('debounces requests, supports overrides, and resolves send payload cleanly', async () => {
    vi.useFakeTimers();

    try {
      let assistRequests = 0;

      testServer.use(
        http.post('/v1/assistant/composer/assist', () => {
          assistRequests += 1;

          return HttpResponse.json({
            enabled: true,
            topic: {
              mode: 'existing',
              topic_id: 'top-auth',
              topic_slug: 'auth-fix',
              topic_title: 'Auth Fix',
              confidence: 0.91,
              referenced_topic_ids: ['top-ref'],
            },
            model_tier: {
              frontier_prob: 0.85,
              recommended_tier: 'frontier',
              gate_prob: 0.8,
              frontier_model: 'openai/gpt-6.2-sol',
              balanced_model: 'anthropic/claude-haiku-5.5',
            },
            delivery: { mode: 'queue', confidence: 0.88 },
            fast_path: {
              kind: 'spawn_session',
              confidence: 0.92,
              auto_execute: true,
              label: 'Spawn codex',
              harness: 'codex',
            },
            nudges: [{ kind: 'needs_location', label: 'Share location', confidence: 0.82 }],
          });
        })
      );

      let latest: ComposerAssistState = createInitialAssistState();
      let warmedLoc = 0;

      const ctrl = createComposerAssistController({
        debounceMs: 250,
        onStateChange: (next) => {
          latest = next;
        },
        onWarmLocation: () => {
          warmedLoc += 1;
        },
      });

      ctrl.schedule(makeScheduleInput('check weather'));
      await vi.advanceTimersByTimeAsync(100);
      ctrl.schedule(makeScheduleInput('check weather and spawn codex'));
      await vi.advanceTimersByTimeAsync(260);

      expect(assistRequests).toBe(1);
      expect(warmedLoc).toBe(1);
      expect(latest.response?.topic?.topic_slug).toBe('auth-fix');

      ctrl.applySlotOption('pick_device', { label: 'laptop', value: 'laptop' });
      ctrl.toggleModelTier();
      ctrl.setTopicOverride({ mode: 'new' });

      const overrides = ctrl.getSendOverrides('');
      expect(overrides.forceNewTopic).toBe(true);
      expect(overrides.topicId).toBeUndefined();
      expect(overrides.modelOverride).toBe('anthropic/claude-haiku-5.5');
      expect(overrides.precomputedFrontierProb).toBe(0.85);
      expect(overrides.fastPath?.device).toBe('laptop');
      expect(overrides.referencedTopicIds).toEqual(['top-ref']);

      const optMsg: ChatMessage = { role: 'user', content: 'x', topic_id: '' };
      const payload: JsonObject = { channel: 'general', content: 'x', topic_id: '' };
      applyAssistToPayload(payload, optMsg, overrides);
      expect(payload.force_new_topic).toBe(true);
      expect(payload.model).toBe('anthropic/claude-haiku-5.5');
      expect(payload.precomputed_frontier_prob).toBe(0.85);
      expect(payload.referenced_topic_ids).toEqual(['top-ref']);

      ctrl.dismissFastPath();
      expect(ctrl.getSendOverrides('').fastPath).toBeUndefined();

      expect(resolveEffectiveDeliveryMode(true, { mode: 'queue' })).toBe('queue');
      expect(resolveEffectiveDeliveryMode(true, { mode: 'queue' }, 'steer')).toBe('steer');
      expect(resolveEffectiveDeliveryMode(false, { mode: 'steer' })).toBe('queue');

      ctrl.dispose();
    } finally {
      vi.useRealTimers();
    }
  });

  it('dispatches server fast-path, modal fallback, chat fallback, and client slash fast-paths', async () => {
    let fastMode = 'handled';

    testServer.use(
      http.post('/v1/assistant/composer/fastpath', () => {
        if (fastMode === 'handled') {
          return HttpResponse.json({
            handled: true,
            kind: 'spawn_session',
            summary: 'Spawned codex on laptop.',
            topic_id: 'top-spawn',
          });
        }

        if (fastMode === 'modal') {
          return HttpResponse.json({
            handled: false,
            kind: 'spawn_session',
            fallback: 'modal',
            modal_prefill: { device: 'mini', harness: 'agy', repo_path: '~', prompt: 'fix brew' },
          });
        }

        return HttpResponse.json({ handled: false, kind: 'spawn_session', fallback: 'chat' });
      })
    );

    const events: string[] = [];

    const baseCtx = {
      channel: 'general',
      focusedTopicId: '',
      isComposer: true,
      text: 'spawn codex on laptop',
      replyTarget: null,
      draft: null,
      clearComposerAfterSend: () => {
        events.push('clear');
      },
      tryHandleSlashCommand: () => {
        events.push('slash');

        return Promise.resolve(true);
      },
      onLoadChannelData: () => {
        events.push('reload');

        return Promise.resolve();
      },
      onOpenSpawnModal: (_onSpawned: () => void, prefill?: { device?: string }) => {
        events.push(`modal:${prefill?.device || ''}`);
      },
      onToast: (msg: string) => {
        events.push(`toast:${msg}`);
      },
    };

    const ok1 = await dispatchComposerFastPath(
      { kind: 'spawn_session', label: 'Spawn codex', device: 'laptop' },
      baseCtx
    );

    expect(ok1).toBe(true);
    expect(events).toEqual(['clear', 'toast:Spawned codex on laptop.', 'reload']);

    events.length = 0;
    fastMode = 'modal';

    const ok2 = await dispatchComposerFastPath(
      { kind: 'spawn_session', label: 'Spawn agy on mini', device: 'mini' },
      baseCtx
    );

    expect(ok2).toBe(true);
    expect(events).toEqual(['modal:mini']);

    events.length = 0;
    fastMode = 'chat';

    const ok3 = await dispatchComposerFastPath(
      { kind: 'spawn_session', label: 'Spawn', device: 'laptop' },
      baseCtx
    );

    expect(ok3).toBe(false);

    const okSlash = await dispatchComposerFastPath(
      { kind: 'slash_tidy', label: 'Tidy topics', slash_command: '/tidy' },
      baseCtx
    );

    expect(okSlash).toBe(true);
    expect(events).toContain('slash');
  });

  it('tracks settled state, omits unsettled fastPath, and executes action library responses', async () => {
    vi.useFakeTimers();

    try {
      let assistCount = 0;

      testServer.use(
        http.post('/v1/assistant/composer/assist', () => {
          assistCount += 1;

          return HttpResponse.json({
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
          });
        }),
        http.post('/v1/assistant/composer/actions/prepare', () =>
          HttpResponse.json({
            action_id: 'reminder_create',
            label: 'Create reminder',
            execution_policy: 'auto',
            target_kind: 'builtin',
            args: { title: 'buy eggs' },
            missing_fields: ['fire_at'],
            ready: false,
            requires_confirm: false,
            ui_surface: {
              kind: 'a2ui',
              data: { root: 'c', components: [{ id: 'c', component: 'Text', text: 'Reminder' }] },
            },
          })
        ),
        http.post('/v1/assistant/composer/actions/execute', async ({ request }) => {
          const body = readJsonObject(toJsonValue(await request.json()));
          const args = getObjectProp(body, 'args');

          if (getStringProp(args, 'preset') === '30m') {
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
            ui_surface: {
              kind: 'a2ui',
              data: { root: 'c', components: [{ id: 'c', component: 'Text', text: 'Pick time' }] },
            },
          });
        })
      );

      let state = createInitialAssistState();

      const ctrl = createComposerAssistController({
        debounceMs: 250,
        onStateChange: (next) => {
          state = next;
        },
      });

      ctrl.schedule(makeScheduleInput('remind me to buy eggs'));
      expect(ctrl.isSettled()).toBe(false);
      expect(ctrl.getSendOverrides('').fastPath).toBeUndefined();

      ctrl.cancelPending();
      expect(state.loading).toBe(false);
      expect(ctrl.isSettled()).toBe(false);
      await vi.advanceTimersByTimeAsync(300);
      expect(assistCount).toBe(0);

      ctrl.schedule(makeScheduleInput('remind me to buy milk'));
      await vi.advanceTimersByTimeAsync(260);
      expect(assistCount).toBe(1);
      expect(ctrl.isSettled()).toBe(true);
      expect(ctrl.getSendOverrides('').fastPath?.action_id).toBe('reminder_create');

      const prepared = await prepareComposerAction({
        action_id: 'reminder_create',
        channel: 'general',
        content: 'remind me to buy eggs',
      });

      expect(prepared.args.title).toBe('buy eggs');
      expect(prepared.missing_fields).toEqual(['fire_at']);
      expect(prepared.ui_surface?.kind).toBe('a2ui');

      const needsInput = await executeComposerAction({
        action_id: 'reminder_create',
        channel: 'general',
        content: 'remind me to buy eggs',
      });

      expect(needsInput.handled).toBe(false);
      expect(needsInput.status).toBe('needs_input');

      const executed = await executeComposerAction({
        action_id: 'reminder_create',
        channel: 'general',
        content: 'remind me to buy eggs',
        args: { title: 'buy eggs', preset: '30m' },
        skip_extract: true,
        confirmed: true,
      });

      expect(executed.handled).toBe(true);
      expect(executed.status).toBe('executed');
      expect(executed.summary).toBe('Reminder set: "buy eggs".');

      ctrl.dispose();
    } finally {
      vi.useRealTimers();
    }
  });

  it('omits Jev topic predictions from direct action requests while keeping explicit focusedTopicId', async () => {
    const executeBodies: JsonObject[] = [];

    testServer.use(
      http.post('/v1/assistant/composer/actions/execute', async ({ request }) => {
        const body = readJsonObject(toJsonValue(await request.json()));

        if (body) {
          executeBodies.push(body);
        }

        return HttpResponse.json({
          handled: true,
          status: 'executed',
          action_id: 'spawn_session',
          summary: 'Spawned codex session.',
        });
      })
    );

    const noopAsync = () => Promise.resolve();

    const baseCtx = {
      channel: 'general',
      focusedTopicId: '',
      isComposer: true,
      text: 'spawn codex on laptop',
      replyTarget: null,
      draft: {
        rawText: 'spawn codex on laptop',
        pendingFiles: [],
        replyTarget: null,
        sandboxMode: 'auto' as const,
        assist: {
          topicId: 'jev-predicted-topic',
          forceNewTopic: true,
        },
      },
      clearComposerAfterSend: () => undefined,
      tryHandleSlashCommand: () => Promise.resolve(false),
      onLoadChannelData: noopAsync,
      onToast: () => undefined,
    };

    const ok1 = await dispatchComposerFastPath(
      {
        kind: 'spawn_session',
        action_id: 'spawn_session',
        label: 'Spawn session',
        device: 'laptop',
      },
      baseCtx
    );

    expect(ok1).toBe(true);
    expect(executeBodies[0]?.topic_id).toBeUndefined();
    expect(executeBodies[0]?.focused_topic_id).toBeUndefined();
    expect(executeBodies[0]?.force_new_topic).toBeUndefined();

    const okForm = await dispatchComposerActionFormSubmit(
      {
        actionId: 'reminder_create',
        label: 'Create reminder',
        mode: 'input',
        args: {},
        uiSurface: { kind: 'a2ui', data: { root: 'c', components: [] } },
        draft: baseCtx.draft,
      },
      { title: 'buy eggs', preset: '30m' },
      { ...baseCtx, focusedTopicId: 'explicit-top-1' }
    );

    expect(okForm.close).toBe(true);
    expect(executeBodies[1]?.topic_id).toBe('explicit-top-1');
    expect(executeBodies[1]?.focused_topic_id).toBe('explicit-top-1');
    expect(executeBodies[1]?.force_new_topic).toBeUndefined();
  });

  it('forwards reply_to_id when replyTarget.msgId is positive and omits it when absent', async () => {
    const prepareBodies: JsonObject[] = [];
    const executeBodies: JsonObject[] = [];

    testServer.use(
      http.post('/v1/assistant/composer/actions/prepare', async ({ request }) => {
        const body = readJsonObject(toJsonValue(await request.json()));

        if (body) {
          prepareBodies.push(body);
        }

        return HttpResponse.json({
          action_id: 'custom.add_digest_rule',
          label: 'Add digest rule',
          execution_policy: 'form',
          target_kind: 'client',
          args: { rule_name: 'Mute PR alert' },
          ready: true,
          requires_confirm: true,
          ui_surface: {
            kind: 'a2ui',
            data: { root: 'c', components: [{ id: 'c', component: 'Text', text: 'Rule' }] },
          },
        });
      }),
      http.post('/v1/assistant/composer/actions/execute', async ({ request }) => {
        const body = readJsonObject(toJsonValue(await request.json()));

        if (body) {
          executeBodies.push(body);
        }

        return HttpResponse.json({
          handled: true,
          status: 'executed',
          action_id: 'custom.add_digest_rule',
          summary: 'Rule added.',
        });
      })
    );

    await prepareComposerAction({
      action_id: 'custom.add_digest_rule',
      channel: 'general',
      content: 'setup digest rule',
    });
    await prepareComposerAction({
      action_id: 'custom.add_digest_rule',
      channel: 'general',
      reply_to_id: 42,
      content: 'setup digest rule',
    });

    expect(prepareBodies[0]?.reply_to_id).toBeUndefined();
    expect(prepareBodies[1]?.reply_to_id).toBe(42);

    const draftWithReply = {
      rawText: 'setup digest rule',
      pendingFiles: [],
      replyTarget: {
        msgId: 77,
        label: 'Assistant',
        topicId: 'top-brief',
        preview: 'Briefing item',
      },
      sandboxMode: 'auto' as const,
    };

    const pop = await prepareActionPopoverState({
      fp: {
        kind: 'custom.add_digest_rule',
        action_id: 'custom.add_digest_rule',
        label: 'Add digest rule',
      },
      channel: 'general',
      focusedTopicId: 'top-brief',
      draft: draftWithReply,
      timezone: 'UTC',
    });

    expect(pop).not.toBeNull();
    expect(prepareBodies[2]?.reply_to_id).toBe(77);

    const noopAsync = () => Promise.resolve();

    const fastCtx = {
      channel: 'general',
      focusedTopicId: 'top-brief',
      isComposer: true,
      text: 'setup digest rule',
      replyTarget: draftWithReply.replyTarget,
      draft: draftWithReply,
      clearComposerAfterSend: () => undefined,
      tryHandleSlashCommand: () => Promise.resolve(false),
      onLoadChannelData: noopAsync,
      onToast: () => undefined,
    };

    await dispatchComposerFastPath(
      {
        kind: 'custom.add_digest_rule',
        action_id: 'custom.add_digest_rule',
        label: 'Add digest rule',
      },
      fastCtx
    );
    expect(executeBodies[0]?.reply_to_id).toBe(77);

    await dispatchComposerFastPath(
      {
        kind: 'custom.add_digest_rule',
        action_id: 'custom.add_digest_rule',
        label: 'Add digest rule',
      },
      { ...fastCtx, replyTarget: null, draft: { ...draftWithReply, replyTarget: null } }
    );
    expect(executeBodies[1]?.reply_to_id).toBeUndefined();

    if (!pop) {
      throw new Error('expected prepared popover');
    }

    await dispatchComposerActionFormSubmit(pop, { rule_name: 'Mute PR alert' }, fastCtx);
    expect(executeBodies[2]?.reply_to_id).toBe(77);
  });
});
