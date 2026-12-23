import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import { api } from '../api';
import { installAppUpdates, isChunkLoadError } from './appUpdates';
import { restoreChatPosition, savedChatPosition } from './reloadPosition';

setupFleetTestServer();

const marker = document.createElement('meta');

let version = 'original';

let checks = 0;

let cleanup: (() => void) | undefined;

function mountUpdates() {
  const host = {
    editing: false,
    modalOpen: false,
    activeChatChannel: 'general',
    activeChatTopic: 'thread',
    updateReady: false,
    refreshingApp: false,
    lastNonFatalError: '',
    handleOnline: vi.fn(),
    toast: vi.fn(),
  };

  const signal = Promise.withResolvers<void>();
  const reload = vi.fn();

  const updates = installAppUpdates(host, () => {
    reload();
    signal.resolve();
  });

  cleanup = () => updates.destroy();

  return { host, reload, reloaded: signal.promise, ...updates };
}

beforeEach(() => {
  checks = 0;
  version = 'original';
  marker.name = 'fleet-build';
  marker.content = 'original';
  document.head.append(marker);
  testServer.use(
    http.get('/', ({ request }) => {
      checks++;
      expect(request.cache).toBe('no-store');

      return HttpResponse.html(`<meta name="fleet-build" content="${version}">`);
    })
  );
});

afterEach(() => {
  cleanup?.();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  marker.remove();
  document.body.replaceChildren();
  localStorage.clear();
  sessionStorage.clear();
});

describe('Fleet app updates', () => {
  it('checks on launch and once per visible interval, resumes and cleans up', async () => {
    vi.useFakeTimers();
    const app = mountUpdates();
    await app.initial;
    expect(checks).toBe(1);
    await vi.advanceTimersByTimeAsync(15 * 60_000);
    expect(checks).toBe(2);
    document.dispatchEvent(new Event('visibilitychange'));
    window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
    await vi.advanceTimersByTimeAsync(1);
    expect(checks).toBe(3);
    expect(app.host.handleOnline).toHaveBeenCalledTimes(1);
    expect(app.reload).not.toHaveBeenCalled();
    app.destroy();
    window.dispatchEvent(new Event('online'));
    await vi.advanceTimersByTimeAsync(15 * 60_000);
    expect(checks).toBe(3);
  });

  it('applies the latest build once on reconnect even if a reload serves stale HTML', async () => {
    const app = mountUpdates();
    await app.initial;
    version = 'new';
    window.dispatchEvent(new Event('online'));
    await app.reloaded;
    expect(app.reload).toHaveBeenCalledTimes(1);
    app.destroy();
    const stale = mountUpdates();
    await stale.initial;
    expect(stale.host.updateReady).toBe(true);
    expect(stale.reload).not.toHaveBeenCalled();
    await stale.refresh();
    expect(stale.reload).toHaveBeenCalledTimes(1);
  });

  it('defers during an upload or modal and rechecks before automatically applying', async () => {
    vi.useFakeTimers();
    const busy = document.createElement('section');
    busy.dataset.updateBusy = 'true';
    document.body.append(busy);
    version = 'next';
    const { host, reload, refresh, initial, reloaded } = mountUpdates();
    await initial;
    expect(host.updateReady).toBe(true);
    await refresh();
    expect(host.toast).toHaveBeenCalled();
    busy.remove();
    host.modalOpen = true;
    await vi.advanceTimersByTimeAsync(2100);
    expect(reload).not.toHaveBeenCalled();
    host.modalOpen = false;
    await vi.advanceTimersByTimeAsync(2100);
    await reloaded;
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it('requires a saved draft for explicit refresh and restores chat context and reading position', async () => {
    const draft = document.createElement('textarea');
    draft.dataset.chatDraft = 'general';
    draft.value = 'unsent';
    const list = document.createElement('div');
    list.dataset.chatMessageList = '';
    Object.defineProperty(list, 'scrollHeight', { value: 700 });
    list.scrollTop = 250;
    document.body.append(list, draft);
    version = 'next';
    const { host, refresh, reload, initial } = mountUpdates();
    await initial;
    expect(host.updateReady).toBe(true);
    await refresh();
    expect(reload).not.toHaveBeenCalled();
    localStorage.setItem('fleet_chat_draft:general', 'unsent');
    await refresh();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(savedChatPosition()).toEqual({ channel: 'general', topic: 'thread' });
    list.scrollTop = 0;
    expect(restoreChatPosition(list, 'general', 'thread')).toBe(true);
    expect(list.scrollTop).toBe(250);
    expect(savedChatPosition()).toBeNull();
    expect(localStorage.getItem('fleet_chat_draft:general')).toBe('unsent');
  });

  it('protects an in-flight write and a blurred unsaved field', async () => {
    const { promise: pending, resolve: finish } = Promise.withResolvers<void>();

    testServer.use(
      http.post('/v1/test/mutate', async () => {
        await pending;

        return HttpResponse.json({});
      })
    );
    const saving = api('POST', '/v1/test/mutate');
    version = 'next';
    const { host, refresh, reload, initial } = mountUpdates();
    await initial;
    expect(host.updateReady).toBe(true);
    expect(reload).not.toHaveBeenCalled();
    finish();
    await saving;
    const field = document.createElement('input');
    document.body.append(field);
    field.value = 'unsaved';
    field.dispatchEvent(new Event('input', { bubbles: true }));
    await refresh();
    expect(reload).not.toHaveBeenCalled();
    field.remove();
    await refresh();
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it('ignores offline and login responses and refreshes on manual request even at the same version', async () => {
    testServer.use(http.get('/', () => HttpResponse.error(), { once: true }));
    const { host, refresh, reload, initial } = mountUpdates();
    await initial;
    expect(host.lastNonFatalError).toBeTruthy();
    testServer.use(http.get('/', () => HttpResponse.html('<title>Login</title>'), { once: true }));
    await refresh();
    expect(host.updateReady).toBe(false);
    expect(reload).not.toHaveBeenCalled();
    await refresh();
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it('detects dynamic import chunk errors and reloads once when a newer build is deployed', async () => {
    expect(
      isChunkLoadError(
        'Failed to fetch dynamically imported module: https://fleet.test/assets/AgentsView-old.js'
      )
    ).toBe(true);
    expect(isChunkLoadError('Importing a module script failed.')).toBe(true);
    expect(isChunkLoadError('Network offline')).toBe(false);

    const app = mountUpdates();
    await app.initial;
    expect(await app.recoverChunkLoad()).toBe(false);
    expect(app.reload).not.toHaveBeenCalled();

    version = 'deployed-next';
    expect(await app.recoverChunkLoad()).toBe(true);
    expect(app.host.updateReady).toBe(true);
    expect(app.reload).toHaveBeenCalledTimes(1);

    app.destroy();
    const afterReload = mountUpdates();
    await afterReload.initial;
    expect(await afterReload.recoverChunkLoad()).toBe(false);
    expect(afterReload.reload).not.toHaveBeenCalled();
  });

  it('defers chunk-load reload when an in-flight write is pending', async () => {
    const { promise: pending, resolve: finish } = Promise.withResolvers<void>();

    testServer.use(
      http.post('/v1/test/chunk-write', async () => {
        await pending;

        return HttpResponse.json({});
      })
    );

    const app = mountUpdates();
    await app.initial;
    const write = api('POST', '/v1/test/chunk-write');
    version = 'deployed-next';

    expect(await app.recoverChunkLoad()).toBe(false);
    expect(app.host.updateReady).toBe(true);
    expect(app.reload).not.toHaveBeenCalled();

    finish();
    await write;
    expect(await app.recoverChunkLoad()).toBe(true);
    expect(app.reload).toHaveBeenCalledTimes(1);
  });
});
