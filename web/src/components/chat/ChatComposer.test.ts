import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import type { ComposerDraftState } from '../../lib/chat/composerMedia';
import { setupFleetTestServer } from '../../test-server.test-utils';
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
    const queueBtn = await screen.findByRole('button', { name: 'Queue message' });

    await fireEvent.click(steerBtn);
    await fireEvent.click(queueBtn);

    expect(sent).toHaveLength(2);
    expect(sent[0]?.deliveryMode).toBe('steer');
    expect(sent[0]?.rawText).toBe('check errors only');
    expect(sent[1]?.deliveryMode).toBe('queue');
    expect(sent[1]?.rawText).toBe('check errors only');
  });
});
