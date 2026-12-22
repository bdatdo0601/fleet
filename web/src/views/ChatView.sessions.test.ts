// oxlint-disable landmines/colocated-tests -- exercises ChatView's session drawer and chat stream together
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
import { mockPostJson, setupFleetTestServer, testServer } from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.modalOpen) {
    appStore.closeModal();
  }

  for (const toast of appStore.toasts.slice()) {
    appStore.dismissToast(toast.id);
  }

  vi.useRealTimers();
  window.location.hash = '';
  localStorage.clear();
});

const build = { session_id: 's1', name: 'Builder', state: 'working', live: true };
const review = { session_id: 's2', name: 'Reviewer', state: 'idle', live: true };

async function openChat() {
  window.location.hash = '#chat';
  await appStore.refresh();
  render(ChatView, { props: { sub: '' } });
  render(ModalHost);
  render(ToastContainer);
  await screen.findByText(/Configure your OpenRouter API key/);
}

async function openSessions() {
  await fireEvent.click(screen.getByRole('button', { name: 'Open Sessions drawer' }));
}

describe('Chat session cards', () => {
  it('replaces progress, approvals and completed turn details without a list request', async () => {
    let loads = 0;

    const completedBuild = {
      ...build,
      state: 'idle',
      summary: 'Tests passed',
      last_digest: { turn_number: 1, final_assistant: 'Build finished' },
    };

    testServer.use(
      http.get('/v1/sessions', () => {
        loads += 1;

        return HttpResponse.json({
          sessions: [{ ...build, live_progress: { phase: 'Planning' } }],
        });
      }),
      http.get('/v1/sessions/s1', () => HttpResponse.json({ session: completedBuild })),
      http.get('/v1/sessions/s1/artifacts', () => HttpResponse.json({ artifacts: [] }))
    );
    await openChat();
    await openSessions();
    await screen.findByText('Planning');

    appStore.dispatchSSE('session_progress', {
      data: { ...build, live_progress: { phase: 'Compiling' } },
    });
    await tick();
    expect(screen.getByText('Compiling')).toBeTruthy();

    appStore.dispatchSSE('session_progress', {
      data: {
        ...build,
        state: 'waiting_permission',
        git_remote_url: 'https://github.com/org/fleet',
        external_links: [
          {
            rel: 'web',
            provider: 'github',
            label: 'org/fleet',
            url: 'https://github.com/org/fleet',
          },
        ],
        git_diff_stat:
          'src/a.ts | 20 +++--\nsrc/b.ts | 4 +\n 2 files changed, 18 insertions(+), 6 deletions(-)',
        pending_action: { action_id: 'a1', tool: 'Run', detail: 'make test' },
        effective_capabilities: { remote_approve: { ok: true } },
      },
    });
    await tick();
    const card = screen.getByText('Builder').closest('article');
    expect(card?.textContent).not.toContain('src/a.ts');
    expect(screen.getByText('2 files')).toBeTruthy();
    expect(screen.getByText('+18').classList.contains('text-ok-text')).toBe(true);
    expect(screen.getByText('-6').classList.contains('text-danger-text')).toBe(true);
    expect(screen.getByText('Run: make test')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Approve' })).toBeTruthy();
    expect(screen.getByRole('link', { name: /^org\/fleet/ }).getAttribute('href')).toBe(
      'https://github.com/org/fleet'
    );
    expect(screen.getByText('Waiting (1)')).toBeTruthy();

    appStore.dispatchSSE('session_progress', { data: completedBuild });
    await tick();
    expect(screen.queryByText('Run: make test')).toBeNull();
    expect(screen.queryByText('2 files')).toBeNull();
    expect(screen.getByText('Tests passed')).toBeTruthy();
    expect(loads).toBe(1);

    const inspectTrigger = screen.getByText('Builder').closest('button');

    if (!inspectTrigger) {
      throw new Error('Expected inspect button for Builder');
    }

    await fireEvent.click(inspectTrigger);
    const dialog = await screen.findByRole('dialog', { name: 'Session: Builder' });
    expect(within(dialog).getByText('Build finished')).toBeTruthy();
  });

  it('loads all sessions even after early progress and keeps updates during the fetch', async () => {
    let release: (() => void) | undefined;
    testServer.use(
      http.get('/v1/sessions', async () => {
        await new Promise<void>((resolve) => {
          release = resolve;
        });

        return HttpResponse.json({ sessions: [build, review] });
      })
    );
    await openChat();
    appStore.dispatchSSE('session_progress', { data: build });
    await openSessions();
    await waitFor(() => expect(release).toBeDefined());
    appStore.dispatchSSE('session_progress', {
      data: { ...build, live_progress: { recent_text: 'Finishing tests' } },
    });
    release?.();
    await screen.findByText('Reviewer');
    expect(screen.getByText('Finishing tests')).toBeTruthy();
  });

  it('sends follow-up via the unified modal while live SSE updates other cards', async () => {
    const replying = { ...review, effective_capabilities: { follow_up_idle: { ok: true } } };
    testServer.use(
      http.get('/v1/sessions', () => HttpResponse.json({ sessions: [build, replying] }))
    );
    await openChat();
    await openSessions();

    const reviewCard = (await screen.findByText('Reviewer')).closest('article');

    if (!reviewCard) {
      throw new Error('Expected article for Reviewer');
    }

    await fireEvent.click(within(reviewCard).getByRole('button', { name: 'Follow-Up' }));
    const dialog = await screen.findByRole('dialog', { name: 'Follow-Up: Reviewer' });
    const promptBox = within(dialog).getByLabelText('Follow-Up Prompt');
    await fireEvent.input(promptBox, { target: { value: 'Check coverage' } });

    appStore.dispatchSSE('session_progress', {
      data: { ...build, live_progress: { phase: 'Packaging' } },
    });
    await screen.findByText('Packaging');
    expect(screen.getByDisplayValue('Check coverage')).toBe(promptBox);

    const followUpPromise = mockPostJson('/v1/sessions/s2/follow-up', {
      session_id: 's2',
      via: 'pty',
      mode: 'auto',
    });

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Send Follow-Up' }));
    expect(await followUpPromise).toEqual({ message: 'Check coverage', mode: 'auto' });
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: 'Follow-Up: Reviewer' })).toBeNull()
    );
  });

  it('refreshes the chat sessions drawer on appStore background refresh', async () => {
    let sessions = [build];
    testServer.use(http.get('/v1/sessions', () => HttpResponse.json({ sessions })));
    await openChat();
    await openSessions();
    await screen.findByText('Builder');

    sessions = [build, review];
    await appStore.refresh({ background: true });
    await screen.findByText('Reviewer');
  });

  it('moves a Codex session to Closed when Rex closes and back on resume', async () => {
    const codex = { ...build, harness: 'codex', backend: 'rex', rex_block: 'block:abc' };
    testServer.use(http.get('/v1/sessions', () => HttpResponse.json({ sessions: [codex] })));
    await openChat();
    await openSessions();
    await screen.findByText('Builder');
    await fireEvent.click(screen.getByRole('button', { name: /Closed/ }));
    await screen.findByText(/Closed \(0\)/);
    appStore.dispatchSSE('session_progress', {
      data: { ...codex, state: 'closed', live: false, close_reason: 'rex_closed' },
    });
    await tick();
    expect(screen.getByText(/Closed \(1\)/)).toBeTruthy();
    expect(screen.getAllByText('Builder')).toHaveLength(1);
    await fireEvent.click(screen.getByRole('button', { name: /Closed/ }));
    expect(screen.queryByText('Builder')).toBeNull();
    appStore.dispatchSSE('session_progress', { data: codex });
    await tick();
    expect(screen.getByText('Builder')).toBeTruthy();
    expect(screen.getByText(/Closed \(0\)/)).toBeTruthy();
  });

  it('checks for unannounced changes only while the Sessions tab is visible', async () => {
    let loads = 0;
    let sessions = [build];
    testServer.use(
      http.get('/v1/sessions', () => {
        loads += 1;

        return HttpResponse.json({ sessions });
      })
    );
    await openChat();
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    await openSessions();
    await screen.findByText('Builder');
    sessions = [{ ...build, name: 'Renamed' }];
    vi.advanceTimersByTime(15_000);
    await screen.findByText('Renamed');
    await fireEvent.click(screen.getByRole('tab', { name: /Topics/i }));
    vi.advanceTimersByTime(30_000);
    await tick();
    expect(loads).toBe(2);
  });

  it('recovers missed changes on reconnect and when returning to the tab', async () => {
    let sessions = [build];
    testServer.use(http.get('/v1/sessions', () => HttpResponse.json({ sessions })));
    await openChat();
    await openSessions();
    await screen.findByText('Builder');
    sessions = [review];
    appStore.dispatchSSE('ready', { reconnected: true });
    await screen.findByText('Reviewer');
    expect(screen.queryByText('Builder')).toBeNull();
    await fireEvent.click(screen.getByRole('tab', { name: /Topics/i }));
    sessions = [build, review];
    await fireEvent.click(screen.getByRole('tab', { name: /Sessions/i }));
    await screen.findByText('Builder');
  });
});

it('summarizes matching sessions on demand and marks a snapshot stale without polling the model', async () => {
  const requests: unknown[] = [];
  let release: (() => void) | undefined;

  testServer.use(
    http.get('/v1/sessions', () => HttpResponse.json({ sessions: [build, review] })),
    http.post('/v1/assistant/sessions/activity', async ({ request }) => {
      requests.push(await request.json());
      await new Promise<void>((resolve) => {
        release = resolve;
      });

      return HttpResponse.json({
        items: [
          { session_id: 's1', text: 'Build passed on Linux.' },
          { session_id: 's2', text: 'Should stay filtered.' },
        ],
      });
    })
  );
  await openChat();
  await openSessions();
  await screen.findByText('Builder');
  await fireEvent.click(screen.getByRole('button', { name: 'Working (1)' }));
  expect(requests).toHaveLength(0);
  await fireEvent.click(screen.getByRole('button', { name: 'Summarize activity' }));
  expect(screen.getByRole('button', { name: /Summarizing/ }).matches(':disabled')).toBe(true);
  await waitFor(() => expect(release).toBeDefined());
  release?.();
  await screen.findByText('Build passed on Linux.');
  expect(requests).toEqual([{ session_ids: ['s1'] }]);
  expect(screen.queryByText('Should stay filtered.')).toBeNull();

  appStore.dispatchSSE('session_progress', {
    data: { ...build, live_progress: { phase: 'Deploying' } },
  });
  await screen.findByText('Deploying');
  expect(screen.getByText(/Activity changed/)).toBeTruthy();
  expect(requests).toHaveLength(1);
  await fireEvent.click(screen.getByRole('button', { name: 'All (2)' }));
  expect(screen.queryByText('Build passed on Linux.')).toBeNull();
});

it('renders Antigravity remote link ahead of Rex on antigravity:rex cards while keeping Rex in Rex / SSH', async () => {
  const agyRemoteURL =
    'https://antigravity.google.com/r/rex-inst-99?p=c%2F74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc';

  const agyRex = {
    session_id: 'laptop:antigravity:74bf2893-9a8',
    device: 'laptop',
    harness: 'antigravity',
    backend: 'rex',
    name: 'AgyRex',
    state: 'idle',
    live: true,
    full_raw_id: '74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc',
    remote_url: agyRemoteURL,
    rex_session: 'agy-rex-sess',
    rex_block: 'blk-9',
    effective_capabilities: { remote_ui: 'antigravity_remote_control' },
  };

  testServer.use(http.get('/v1/sessions', () => HttpResponse.json({ sessions: [agyRex] })));
  await openChat();
  await openSessions();
  await screen.findByText('AgyRex');

  const card = screen.getByText('AgyRex').closest('article');
  expect(card).toBeTruthy();
  const primaryLink = screen.getByRole('link', { name: 'Antigravity ↗' });
  expect(primaryLink.getAttribute('href')).toBe(agyRemoteURL);
  expect(screen.queryByRole('link', { name: /^Rex(?:Pocket)? ↗$/ })).toBeNull();

  await fireEvent.click(screen.getByRole('button', { name: 'Rex / SSH' }));
  expect(screen.getByRole('link', { name: /^Rex(?:Pocket)? ↗$/ })).toBeTruthy();
});
