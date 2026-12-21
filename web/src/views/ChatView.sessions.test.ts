// oxlint-disable landmines/colocated-tests -- exercises ChatView's session drawer and chat stream together
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import ChatView from './ChatView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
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
  await screen.findByText(/Configure your OpenRouter API key/);
}

async function openSessions() {
  await fireEvent.click(screen.getByRole('button', { name: 'Open Sessions drawer' }));
}

describe('Chat session cards', () => {
  it('replaces progress, approvals and completed turn details without a list request', async () => {
    let loads = 0;
    testServer.use(
      http.get('/v1/sessions', () => {
        loads += 1;

        return HttpResponse.json({
          sessions: [{ ...build, live_progress: { phase: 'Planning' } }],
        });
      })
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

    appStore.dispatchSSE('session_progress', {
      data: {
        ...build,
        state: 'idle',
        summary: 'Tests passed',
        last_digest: { final_assistant: 'Build finished' },
      },
    });
    await tick();
    expect(screen.queryByText('Run: make test')).toBeNull();
    expect(screen.queryByText('2 files')).toBeNull();
    expect(screen.getByText('Tests passed')).toBeTruthy();
    await fireEvent.click(screen.getByRole('button', { name: /Details ▾/ }));
    expect(screen.getByText('Build finished')).toBeTruthy();
    expect(loads).toBe(1);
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

  it('keeps a draft focused without pausing updates to other cards', async () => {
    const replying = { ...review, effective_capabilities: { follow_up_idle: { ok: true } } };
    testServer.use(
      http.get('/v1/sessions', () => HttpResponse.json({ sessions: [build, replying] }))
    );
    await openChat();
    await openSessions();
    const field = await screen.findByRole('textbox', { name: 'Follow-up prompt for Reviewer' });
    field.focus();
    await fireEvent.input(field, { target: { value: 'Check coverage' } });
    appStore.dispatchSSE('session_progress', {
      data: { ...review, state: 'working', summary: 'Reading diff' },
    });
    appStore.dispatchSSE('session_progress', {
      data: { ...build, live_progress: { phase: 'Packaging' } },
    });
    await tick();
    expect(screen.getByText('Packaging')).toBeTruthy();
    expect(document.activeElement).toBe(field);
    expect(screen.getByDisplayValue('Check coverage')).toBe(field);
    field.blur();
    await screen.findByText('Reading diff');
  });

  it('moves sessions between live and closed without leaving duplicate cards', async () => {
    testServer.use(http.get('/v1/sessions', () => HttpResponse.json({ sessions: [build] })));
    await openChat();
    await openSessions();
    await screen.findByText('Builder');
    await fireEvent.click(screen.getByRole('button', { name: /Closed/ }));
    await screen.findByText(/Closed \(0\)/);
    appStore.dispatchSSE('session_progress', { data: { ...build, state: 'closed', live: false } });
    await tick();
    expect(screen.getByText(/Closed \(1\)/)).toBeTruthy();
    appStore.dispatchSSE('session_progress', { data: build });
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

it('renders Antigravity remote link ahead of Rex on antigravity:rex cards while keeping Rex in Details', async () => {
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

  await fireEvent.click(screen.getByRole('button', { name: /Details ▾/ }));
  expect(screen.getByRole('link', { name: /^Rex(?:Pocket)? ↗$/ })).toBeTruthy();
});
