import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import type { ComposerFastPathHint } from '../../lib/chat/composerAssist';
import type { ComposerDraftState } from '../../lib/chat/composerMedia';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ChatComposer from './ChatComposer.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  localStorage.clear();
});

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
});
