// oxlint-disable landmines/colocated-tests -- split from ChatView.test.ts to stay under max-lines
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import { appStore } from '../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  appStore.closeModal();

  for (const toast of appStore.toasts.slice()) {
    appStore.dismissToast(toast.id);
  }

  localStorage.clear();
});

it('groups spawn targets and clears the draft only after a successful modal submission', async () => {
  const prompt = 'spawn a session to review this change';
  const repo = '~/workspace/fleet';
  const requests: unknown[] = [];
  let attempts = 0;
  let finish: () => void = () => undefined;

  const pending = new Promise<void>((resolve) => {
    finish = resolve;
  });

  testServer.use(
    http.get('/v1/devices', () => HttpResponse.json({ devices: [{ name: 'laptop' }] })),
    http.post('/v1/assistant/composer/assist', () =>
      HttpResponse.json({
        enabled: true,
        fast_path: { kind: 'spawn_session', harness: 'codex', label: 'Spawn codex' },
        nudges: [
          {
            kind: 'pick_device',
            label: 'Pick device',
            options: [{ value: 'laptop' }, { value: 'desktop' }],
          },
          { kind: 'pick_repo', label: 'Pick repo', options: [{ label: 'fleet', value: repo }] },
        ],
      })
    ),
    http.post('/v1/assistant/composer/fastpath', async ({ request }) => {
      requests.push(await request.json());

      return HttpResponse.json({
        handled: false,
        fallback: 'modal',
        modal_prefill: {
          device: 'laptop',
          repo_path: repo,
          harness: 'codex',
          prompt: 'review this change',
        },
      });
    }),
    http.post('/v1/sessions/spawn', async () => {
      attempts += 1;

      if (attempts === 1) {
        return HttpResponse.json({ error: 'Try again' }, { status: 400 });
      }

      await pending;

      return HttpResponse.json({
        session_name: 'review',
        target_device: 'laptop',
        backend: 'rex',
        harness: 'codex',
      });
    })
  );

  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ModalHost);

  const input = await screen.findByPlaceholderText('Message assistant…');
  await fireEvent.input(input, { target: { value: prompt } });
  const options = await screen.findByRole('button', { name: 'Spawn options' });
  expect(screen.queryByText('desktop')).toBeNull();
  await fireEvent.click(options);
  await fireEvent.change(screen.getByLabelText('Device'), { target: { value: 'laptop' } });
  await fireEvent.change(screen.getByLabelText('Repository'), { target: { value: repo } });
  expect(requests).toHaveLength(0);
  await fireEvent.keyDown(options, { key: 'Escape' });
  expect(screen.queryByLabelText('Repository')).toBeNull();

  await fireEvent.click(screen.getByText('Spawn codex on laptop · fleet'));
  await screen.findByRole('dialog');
  expect(requests).toMatchObject([{ device: 'laptop', repo_path: repo, harness: 'codex' }]);
  expect(screen.getByRole('region', { name: 'Session configuration' }).textContent).toContain(repo);
  await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(screen.getByDisplayValue(prompt)).toBe(input);

  expect(localStorage.getItem('fleet_chat_draft:general')).toBe(prompt);
  await fireEvent.keyDown(input, { key: 'Tab' });
  await fireEvent.click(await screen.findByRole('button', { name: 'Spawn Session' }));
  await waitFor(() =>
    expect(appStore.toasts.some((t) => t.message.includes('Try again'))).toBe(true)
  );
  expect(screen.getByDisplayValue(prompt)).toBe(input);

  await fireEvent.click(screen.getByRole('button', { name: 'Spawn Session' }));
  expect(screen.getByRole('button', { name: 'Spawning…' }).matches(':disabled')).toBe(true);
  expect(screen.getByRole('button', { name: 'Close modal' }).matches(':disabled')).toBe(true);
  await fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' });
  expect(screen.getByRole('button', { name: 'Cancel' }).matches(':disabled')).toBe(true);
  expect(screen.getByDisplayValue(prompt)).toBe(input);
  finish();
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(attempts).toBe(2);
  expect(screen.queryByDisplayValue(prompt)).toBeNull();
  expect(localStorage.getItem('fleet_chat_draft:general')).toBeNull();
});

it('lets the user review a similar session and explicitly send an edited follow-up', async () => {
  const requests: unknown[] = [];
  const prompt = 'Spawn codex to repair chat search';

  testServer.use(
    http.post('/v1/assistant/composer/assist', () =>
      HttpResponse.json({
        enabled: true,
        fast_path: { kind: 'spawn_session', harness: 'codex', auto_execute: true },
        nudges: [
          {
            kind: 'overlapping_session',
            label: 'Similar work',
            detail: 'Repair chat search',
            options: [{ label: 'builder', value: 's1' }],
          },
        ],
      })
    ),
    http.post('/v1/sessions/s1/follow-up', async ({ request }) => {
      requests.push(await request.json());

      return HttpResponse.json({ session_id: 's1', via: 'queue', mode: 'queue_next' });
    })
  );

  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ModalHost);

  const input = await screen.findByPlaceholderText('Message assistant…');
  await fireEvent.input(input, { target: { value: prompt } });
  const match = await screen.findByRole('button', { name: /Follow up with @builder/ });
  expect(screen.getByText('Spawn codex')).toBeTruthy();
  await fireEvent.click(match);
  await screen.findByText('Follow-Up: builder');
  expect(screen.getByText('Repair chat search')).toBeTruthy();
  expect(requests).toHaveLength(0);
  await fireEvent.click(screen.getByRole('button', { name: 'Close modal' }));
  expect(screen.getByDisplayValue(prompt)).toBe(input);

  await fireEvent.click(match);
  const field = await screen.findByLabelText('Follow-Up Prompt');
  expect(field instanceof HTMLTextAreaElement && field.value).toContain(prompt);
  await fireEvent.input(field, { target: { value: 'Include archived topics.' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Send Follow-Up' }));
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(requests).toEqual([{ message: 'Include archived topics.', mode: 'auto' }]);
  expect(screen.queryByDisplayValue(prompt)).toBeNull();
  expect(localStorage.getItem('fleet_chat_draft:general')).toBeNull();

  await fireEvent.input(input, { target: { value: prompt } });
  await screen.findByText('Similar work');
  await fireEvent.click(screen.getByRole('button', { name: 'Use normal chat instead' }));
  expect(screen.queryByText('Similar work')).toBeNull();
});
