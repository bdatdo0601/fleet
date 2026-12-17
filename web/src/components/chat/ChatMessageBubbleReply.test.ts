import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { ChatMessage } from '../../lib/types';
import ChatMessageBubble from './ChatMessageBubble.svelte';

afterEach(() => {
  cleanup();
});

const assistantMessage = {
  id: 42,
  role: 'assistant',
  model: 'anthropic/claude-sonnet-5.5',
  created_at: '2026-12-09T04:00:00Z',
  content: 'Deploy looks fine.',
  prompt_tokens: 12_345,
  cached_tokens: 10_000,
  completion_tokens: 3456,
  cost_usd: 0.012_34,
} satisfies ChatMessage;

describe('ChatMessageBubble reply gestures and usage line', () => {
  it('sets the reply target on double click of message text, not of controls', async () => {
    const onSetReplyTarget = vi.fn();

    const { container } = render(ChatMessageBubble, {
      props: { message: assistantMessage, onSetReplyTarget },
    });

    await fireEvent.dblClick(screen.getByText('Deploy looks fine.'));
    expect(onSetReplyTarget).toHaveBeenCalledTimes(1);
    expect(onSetReplyTarget).toHaveBeenCalledWith(assistantMessage);

    await fireEvent.dblClick(screen.getByRole('button', { name: 'Copy message' }));
    expect(onSetReplyTarget).toHaveBeenCalledTimes(1);

    expect(container.querySelector('[data-msg-id="42"]')?.className).toContain(
      'touch-manipulation'
    );
  });

  it('sets the reply target on a touch double tap', async () => {
    const onSetReplyTarget = vi.fn();
    render(ChatMessageBubble, { props: { message: assistantMessage, onSetReplyTarget } });

    const text = screen.getByText('Deploy looks fine.');

    const tap = () => {
      const ev = new MouseEvent('pointerup', { bubbles: true, clientX: 20, clientY: 20 });

      Object.defineProperty(ev, 'pointerType', { value: 'touch' });

      return fireEvent(text, ev);
    };

    await tap();
    expect(onSetReplyTarget).not.toHaveBeenCalled();
    await tap();
    expect(onSetReplyTarget).toHaveBeenCalledTimes(1);
  });

  it('does not offer double-tap reply for unsent optimistic messages', async () => {
    const onSetReplyTarget = vi.fn();
    render(ChatMessageBubble, {
      props: {
        message: { ...assistantMessage, id: 0, _clientID: 'c1', _sendState: 'pending' },
        onSetReplyTarget,
      },
    });

    await fireEvent.dblClick(screen.getByText('Deploy looks fine.'));
    expect(onSetReplyTarget).not.toHaveBeenCalled();
  });

  it('renders the model on the same compact, scrollable line as tokens and cost', () => {
    const { container } = render(ChatMessageBubble, { props: { message: assistantMessage } });

    const usage = container.querySelector('[data-msg-usage]');

    expect(usage?.textContent.replace(/\s+/g, ' ').trim()).toBe(
      'claude-sonnet-5.5 · 12.3k/3.5k tok · 81% cached · $0.012'
    );
    expect(usage?.className).toContain('overflow-x-auto');
    expect(usage?.className).toContain('whitespace-nowrap');
    expect(usage?.getAttribute('title')).toContain('12345 in (10000 cached) / 3456 out tokens');

    expect(screen.getAllByText('claude-sonnet-5.5')).toHaveLength(1);
  });
});
