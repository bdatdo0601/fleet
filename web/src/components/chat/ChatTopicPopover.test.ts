import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TopicRecord } from '../../lib/chat/topics';
import type { ChatMessage } from '../../lib/types';
import ChatTopicPopover from './ChatTopicPopover.svelte';

afterEach(() => {
  cleanup();
});

const message = { id: 7, role: 'user', content: 'hi', topic_id: 't1' } satisfies ChatMessage;

function renderPopover(topic: TopicRecord) {
  const onClose = vi.fn();
  const onSetTopicStatus = vi.fn();

  render(ChatTopicPopover, {
    props: {
      topic,
      message,
      focusedTopicID: '',
      onClose,
      onToggleFocus: vi.fn(),
      onReply: vi.fn(),
      onMoveTopic: vi.fn(),
      onSplitTopic: vi.fn(),
      onSetTopicStatus,
      onToneChanged: vi.fn(),
    },
  });

  return { onClose, onSetTopicStatus };
}

describe('ChatTopicPopover close topic', () => {
  it('marks an ongoing topic as done', async () => {
    const { onClose, onSetTopicStatus } = renderPopover({
      id: 't1',
      title: 'Deploy',
      slug: 'deploy',
      status: 'ongoing',
    });

    await fireEvent.click(screen.getByRole('button', { name: '✓ Close topic' }));

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onSetTopicStatus).toHaveBeenCalledWith('t1', 'done');
  });

  it('reopens a closed topic', async () => {
    const { onSetTopicStatus } = renderPopover({
      id: 't1',
      title: 'Deploy',
      slug: 'deploy',
      status: 'done',
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Reopen topic' }));

    expect(onSetTopicStatus).toHaveBeenCalledWith('t1', 'ongoing');
  });
});
