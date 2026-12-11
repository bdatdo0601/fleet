// oxlint-disable landmines/colocated-tests -- split from ChatView.test.ts to stay under max-lines
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { appStore } from '../lib/stores/app.svelte';
import type { NavContext } from '../lib/types';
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

async function openDetailsElement(selector: string) {
  const el = document.querySelector(selector);

  if (!(el instanceof HTMLDetailsElement)) {
    throw new Error(`Expected HTMLDetailsElement for ${selector}`);
  }

  el.open = true;
  await fireEvent(el, new Event('toggle'));
}

describe('ChatView channel switching and lazy timeline details', () => {
  it('clears stale messages on channel switch, fetches target messages without bootstrap waterfall, and supports inline error retry', async () => {
    let channelsFetchCount = 0;
    let releaseChannelsSwitch: (() => void) | undefined;
    let releaseWorkMessages: (() => void) | undefined;
    let failWorkMessages = false;

    testServer.use(
      http.get('/v1/assistant/channels', async () => {
        channelsFetchCount += 1;

        if (channelsFetchCount > 1) {
          await new Promise<void>((resolve) => {
            releaseChannelsSwitch = resolve;
          });
        }

        return HttpResponse.json({
          channels: [
            { id: 'general', title: '#general' },
            { id: 'work', title: '#work' },
          ],
        });
      }),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: { configured: true, sandbox: { enabled: false } },
        })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [] })),
      http.get('/v1/assistant/messages', async ({ request }) => {
        const url = new URL(request.url);
        const ch = url.searchParams.get('channel');

        if (ch === 'general') {
          return HttpResponse.json({
            messages: [
              {
                id: 1,
                role: 'assistant',
                channel_id: 'general',
                content: 'General channel greeting',
                created_at: new Date().toISOString(),
              },
            ],
            topics: [],
          });
        }

        if (ch === 'work') {
          if (failWorkMessages) {
            return HttpResponse.json({ error: 'Work store timeout' }, { status: 500 });
          }

          if (releaseWorkMessages === undefined) {
            await new Promise<void>((resolve) => {
              releaseWorkMessages = resolve;
            });
          }

          return HttpResponse.json({
            messages: [
              {
                id: 2,
                role: 'assistant',
                channel_id: 'work',
                content: 'Work channel loaded cleanly',
                created_at: new Date().toISOString(),
              },
            ],
            topics: [],
          });
        }

        return HttpResponse.json({ messages: [], topics: [] });
      })
    );

    window.location.hash = '#chat/general';
    await appStore.refresh();

    let view: ReturnType<typeof render> | null = null;

    const navCtx: Partial<NavContext> = {
      navigate: (hash: string) => {
        window.location.hash = hash;
        const nextSub = hash.startsWith('#chat/') ? hash.slice('#chat/'.length) : '';
        void view?.rerender({ sub: nextSub, ctx: navCtx });
      },
    };

    view = render(ChatView, { props: { sub: 'general', ctx: navCtx } });
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('General channel greeting');

    const channelSelect = screen.getByRole('combobox', { name: 'Channel' });
    await fireEvent.change(channelSelect, { target: { value: 'work' } });

    await screen.findByText('Loading #work…');
    expect(screen.queryByText('General channel greeting')).toBeNull();
    expect(screen.queryByText('Loading #general…')).toBeNull();
    await waitFor(() => {
      expect(releaseWorkMessages).toBeTypeOf('function');
    });

    releaseWorkMessages?.();
    await screen.findByText('Work channel loaded cleanly');
    expect(screen.queryByText('Loading #work…')).toBeNull();

    releaseChannelsSwitch?.();

    await fireEvent.change(channelSelect, { target: { value: 'general' } });
    await screen.findByText('General channel greeting');
    releaseChannelsSwitch?.();

    failWorkMessages = true;
    await fireEvent.change(channelSelect, { target: { value: 'work' } });

    await screen.findByText(/Failed to load #work: Work store timeout/);
    expect(screen.queryByText('General channel greeting')).toBeNull();
    expect(screen.queryByText(/Short-term thread in #work is empty/)).toBeNull();

    failWorkMessages = false;
    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Work channel loaded cleanly');
  });

  it('lazily mounts collapsed work timeline and sandbox run details until expanded', async () => {
    testServer.use(
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [{ id: 'work', title: '#work' }],
        })
      ),
      http.get('/v1/assistant/status', () =>
        HttpResponse.json({
          config: { configured: true, sandbox: { enabled: false } },
        })
      ),
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [] })),
      http.get('/v1/assistant/messages', () =>
        HttpResponse.json({
          messages: [
            {
              id: 30,
              role: 'assistant',
              channel_id: 'work',
              content: 'Summary reply in work channel.',
              created_at: new Date().toISOString(),
              widgets: [
                {
                  kind: 'tool_steps',
                  data: {
                    reasoning: 'Hidden reasoning until timeline expanded.',
                    tool_calls: 1,
                    steps: [
                      {
                        call_id: 'step-1',
                        name: 'vault_read',
                        summary: 'notes.md',
                        args_preview: 'secret-args-preview',
                        output_preview: 'secret-output-preview',
                        status: 'ok',
                      },
                    ],
                  },
                },
                {
                  kind: 'sandbox_run',
                  data: {
                    lang: 'python',
                    exit_code: 0,
                    code: 'print("sandbox-code-marker")',
                    stdout: 'sandbox-stdout-marker',
                  },
                },
              ],
            },
          ],
          topics: [],
        })
      )
    );

    window.location.hash = '#chat/work';
    await appStore.refresh();
    render(ChatView, { props: { sub: 'work' } });
    render(ModalHost);
    render(ToastContainer);

    await screen.findByText('Summary reply in work channel.');
    expect(screen.queryByText('Hidden reasoning until timeline expanded.')).toBeNull();
    expect(screen.queryByText('secret-args-preview')).toBeNull();
    expect(screen.queryByText('sandbox-stdout-marker')).toBeNull();

    await openDetailsElement('details.group\\/timeline');

    await screen.findByText('Hidden reasoning until timeline expanded.');
    expect(screen.queryByText('secret-args-preview')).toBeNull();
    expect(screen.queryByText('sandbox-stdout-marker')).toBeNull();

    await openDetailsElement('details.group\\/step');
    await screen.findByText('secret-args-preview');
    await screen.findByText('secret-output-preview');

    await openDetailsElement('details.group');
    await screen.findByText('sandbox-stdout-marker');
  });
});
