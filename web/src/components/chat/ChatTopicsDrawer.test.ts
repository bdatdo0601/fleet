import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ChatTopicsDrawer from './ChatTopicsDrawer.svelte';

afterEach(cleanup);

const first = { id: 'a', title: 'Build', channel_id: 'general', attention_state: 'running' };
const second = { id: 'b', title: 'Review', channel_id: 'work', pinned: true };

function setup() {
  const callbacks = {
    onFocusTopic: vi.fn(),
    onStopTopic: vi.fn(),
    onTogglePin: vi.fn(),
    onToggleStatus: vi.fn(),
    onRenameTopic: vi.fn(),
    onMergeTopic: vi.fn(),
    onMoveTopicChannel: vi.fn(),
    onToneChange: vi.fn(),
    onCreateTopic: vi.fn(),
    onClose: vi.fn(),
  };

  render(ChatTopicsDrawer, {
    props: {
      open: true,
      activeTab: 'topics',
      showSessionsTab: true,
      focusedTopicId: first.id,
      topics: [first, second],
      writableChannels: [{ id: 'general' }, { id: 'work' }],
      ...callbacks,
    },
  });

  return callbacks;
}

function click(name: string | RegExp) {
  return fireEvent.click(screen.getByRole('button', { name }));
}

describe('ChatTopicsDrawer', () => {
  it('keeps section actions out of tab navigation and moves keyboard focus between tabs', async () => {
    const { onCreateTopic } = setup();
    const tabs = screen.getByRole('tablist', { name: 'Drawer sections' });
    const header = tabs.parentElement;

    if (!header) {
      throw new Error('Missing drawer header');
    }

    expect(within(header).getAllByRole('button')).toEqual([
      screen.getByRole('button', { name: 'Close drawer' }),
    ]);
    await click('+ New');
    expect(onCreateTopic).toHaveBeenCalledOnce();
    await fireEvent.keyDown(screen.getByRole('tab', { name: /Topics/ }), { key: 'ArrowRight' });
    expect(document.activeElement).toBe(screen.getByRole('tab', { name: /Sessions/ }));
  });

  it('toggles focus from the card, opens another channel and keeps Stop visible', async () => {
    const { onFocusTopic, onStopTopic } = setup();
    expect(screen.queryByRole('button', { name: /^(Focus|Focused|Open|Pin|Rename)$/ })).toBeNull();
    await click('Stop');
    expect(onStopTopic).toHaveBeenCalledWith('a', first);
    await click('Build');
    expect(onFocusTopic).toHaveBeenCalledWith('', null);
    await click(/Review Pinned/);
    expect(onFocusTopic).toHaveBeenLastCalledWith('b', second);
  });

  it('opens one action panel at a time and dismisses it before the drawer', async () => {
    const { onTogglePin, onClose, onRenameTopic } = setup();
    await click('Actions for Review');
    await click('Unpin');
    expect(onTogglePin).toHaveBeenCalledWith(second);
    await click('Actions for Review');
    await click('Actions for Build');
    expect(screen.queryByRole('button', { name: 'Unpin' })).toBeNull();
    await click('Rename');
    const title = screen.getByRole('textbox', { name: 'New topic title' });
    expect(document.activeElement).toBe(title);
    await fireEvent.input(title, { target: { value: 'Build again' } });
    await click('Save');
    expect(onRenameTopic).toHaveBeenCalledWith(first, 'Build again');
    await click('Actions for Build');
    await click('Color');
    const auto = screen.getByRole('button', { name: 'Auto' });
    expect(document.activeElement).toBe(auto);
    await fireEvent.keyDown(auto, { key: 'Escape' });
    expect(onClose).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for Build' }));
    expect(screen.queryByRole('button', { name: 'Auto' })).toBeNull();
  });

  it('routes secondary actions to the selected topic', async () => {
    const { onMoveTopicChannel, onMergeTopic, onToggleStatus } = setup();
    await click('Actions for Build');
    await click('Move');
    await click('#work');
    expect(onMoveTopicChannel).toHaveBeenCalledWith(first, 'work');
    await click('Actions for Build');
    await click('Merge');
    await click(/#work.*Review/);
    expect(onMergeTopic).toHaveBeenCalledWith(first, second);
    await click('Actions for Build');
    await click('Done');
    expect(onToggleStatus).toHaveBeenCalledWith(first, 'done');
  });

  it('shows Reopen button, Continued badge, linked briefings, and attached sessions on closed topics', async () => {
    const onToggleStatus = vi.fn();

    render(ChatTopicsDrawer, {
      props: {
        open: true,
        activeTab: 'topics',
        showSessionsTab: true,
        focusedTopicId: '',
        topics: [
          {
            id: 'top-closed-1',
            title: 'Done Follow-up',
            slug: 'done-follow-up',
            channel_id: 'general',
            status: 'done',
            attention_state: 'done',
            continued_from_topic_id: 'top-prev',
            linked_briefings: [
              {
                briefing_id: 'br-1',
                headline: 'CI failure check',
                state: 'watching',
                urgency: 'action',
              },
            ],
            attached_sessions: [
              {
                session_id: 'laptop:codex:worker-1',
                owner_kind: 'topic',
                owner_id: 'top-closed-1',
                source: 'direct',
              },
            ],
          },
        ],
        writableChannels: [{ id: 'general' }],
        onToggleStatus,
      },
    });

    await click(/Done/i);
    await screen.findByText('Continued');
    await screen.findByText('CI failure check');
    await screen.findByText('worker-1');
    await click('Reopen');
    expect(onToggleStatus).toHaveBeenCalledWith(
      expect.objectContaining({ id: 'top-closed-1' }),
      'ongoing'
    );
  });
});
