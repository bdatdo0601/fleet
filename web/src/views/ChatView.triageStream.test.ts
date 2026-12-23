// oxlint-disable landmines/colocated-tests -- split from ChatView.test.ts to stay under max-lines
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.modalOpen) {
    appStore.closeModal(false);
  }

  for (const toastItem of appStore.toasts.slice()) {
    appStore.dismissToast(toastItem.id);
  }

  window.location.hash = '';
  localStorage.clear();
});

it('hides silent triage workers and shows trigger context for escalated runs', async () => {
  let messagesLoaded = 0;

  testServer.use(
    http.get('/v1/assistant/channels', () =>
      HttpResponse.json({ channels: [{ id: 'general', title: 'General' }] })
    ),
    http.get('/v1/assistant/status', () =>
      HttpResponse.json({
        config: { configured: true, default_chat_model: 'google/gemini-4-neon' },
      })
    ),
    http.get('/v1/assistant/messages', () => {
      messagesLoaded += 1;

      return HttpResponse.json({
        messages: [],
        topics: [],
        active_runs: [],
        queued_count: 0,
        snapshot_seq: 1,
      });
    }),
    http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [] })),
    http.get('/v1/assistant/approvals', () => HttpResponse.json({ approvals: [] })),
    http.get('/v1/assistant/workspace/files', () => HttpResponse.json({ files: [] }))
  );

  window.location.hash = '#chat';
  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ModalHost);
  render(ToastContainer);

  await screen.findByText(/Short-term thread in #general is empty/);
  await waitFor(() => {
    expect(messagesLoaded).toBeGreaterThan(0);
  });

  appStore.dispatchSSE('run.started', {
    seq: 2,
    run_id: 'ev-silent-ui',
    channel_id: 'general',
    data: {
      run_id: 'ev-silent-ui',
      source: 'briefing_synthesize',
      visibility: 'silent',
      model: 'google/gemini-4-neon',
      phase: 'thinking',
    },
  });
  await waitFor(() => {
    expect(screen.queryByText(/Thinking \(gemini-4-neon\)/)).toBeNull();
  });
  appStore.dispatchSSE('run.ended', {
    seq: 3,
    run_id: 'ev-silent-ui',
    channel_id: 'general',
    data: { status: 'completed', visibility: 'silent' },
  });

  appStore.dispatchSSE('run.started', {
    seq: 4,
    run_id: 'ev-triage-1',
    channel_id: 'general',
    topic_id: 'top-new-triage',
    data: {
      run_id: 'ev-triage-1',
      topic_id: 'top-new-triage',
      topic_title: 'API Latency Spike',
      source: 'triage_escalate',
      trigger_source: 'triage_escalate',
      trigger_preview: 'p99 exceeded 2s threshold',
      model: 'google/gemini-4-neon',
      phase: 'thinking',
      started_at: new Date().toISOString(),
    },
  });

  expect(await screen.findByText('Triggered by Triage')).toBeTruthy();
  expect(screen.getByText('p99 exceeded 2s threshold')).toBeTruthy();
  expect(screen.getByText('API Latency Spike')).toBeTruthy();

  appStore.dispatchSSE('run.ended', {
    seq: 5,
    run_id: 'ev-triage-1',
    channel_id: 'general',
    topic_id: 'top-new-triage',
    data: { status: 'silent' },
  });

  await waitFor(() => {
    expect(screen.queryByText('Triggered by Triage')).toBeNull();
    expect(screen.queryByText('p99 exceeded 2s threshold')).toBeNull();
  });
});
