// oxlint-disable landmines/colocated-tests -- exercises ChatMessageList + ChatTopicPopover wiring through ChatView
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import ToastContainer from '../components/ToastContainer.svelte';
import { type JsonObject, readJsonObject } from '../lib/decode';
import { appStore } from '../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  for (const toastItem of appStore.toasts.slice()) {
    appStore.dismissToast(toastItem.id);
  }

  window.location.hash = '';
  localStorage.clear();
});

const topic = {
  id: 'top-1',
  channel_id: 'general',
  slug: 'deploy',
  title: 'Deploy pipeline',
  status: 'ongoing',
  attention_state: 'open',
  updated_at: new Date().toISOString(),
};

function useChatFixtures() {
  const patches: { id: string; body: JsonObject }[] = [];

  testServer.use(
    http.get('/v1/assistant/channels', () =>
      HttpResponse.json({ channels: [{ id: 'general', title: 'General' }] })
    ),
    http.get('/v1/assistant/status', () =>
      HttpResponse.json({ config: { configured: true, sandbox: { enabled: false } } })
    ),
    http.get('/v1/assistant/messages', () =>
      HttpResponse.json({
        messages: [
          {
            id: 1,
            role: 'assistant',
            content: 'Deploy finished.',
            channel_id: 'general',
            topic_id: topic.id,
            created_at: new Date().toISOString(),
          },
        ],
        topics: [topic],
        has_more: false,
      })
    ),
    http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [topic] })),
    http.patch('/v1/assistant/topics/:id', async ({ params, request }) => {
      const body = readJsonObject(await request.json()) ?? {};
      patches.push({ id: String(params.id), body });

      return HttpResponse.json({ topic: { ...topic, ...body } });
    })
  );

  return patches;
}

async function openTopicPopover() {
  window.location.hash = '#chat';
  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ToastContainer);

  await screen.findByText('Deploy finished.');
  await fireEvent.click(screen.getByTitle('Deploy pipeline ($deploy) — click for topic actions'));
}

describe('ChatView topic pill popover actions after the popover closes', () => {
  it('closes the topic via PATCH status=done', async () => {
    const patches = useChatFixtures();
    await openTopicPopover();

    await fireEvent.click(screen.getByRole('button', { name: '✓ Close topic' }));

    await waitFor(() => expect(patches).toEqual([{ id: 'top-1', body: { status: 'done' } }]));
    expect(document.querySelector('[data-topic-popover]')).toBeNull();
  });

  it('focuses the topic from the popover', async () => {
    useChatFixtures();
    await openTopicPopover();

    await fireEvent.click(screen.getByRole('button', { name: 'Focus this topic' }));

    await waitFor(() => expect(localStorage.getItem('fleet_chat_topic:general')).toBe('top-1'));
    expect(document.querySelector('[data-topic-popover]')).toBeNull();
  });
});
