import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import { getStringProp, type JsonObject, parseJsonObject } from '../decode';
import type { ChatMessage } from '../types';
import { createInitialChatViewState } from './chatActions';
import { buildMergedMessages, createChatRuntimeMaps } from './chatHelpers';
import { createChatSendController } from './chatSend';
import type { ComposerDraftState } from './composerMedia';
import { mergeChatMessages } from './streamMerge';
import type { WidgetActionSelection } from './widgetActionState';
import { classifyWidgetAction } from './widgetBridgeTheme';

setupFleetTestServer();

function makeComposerDraft(rawText: string) {
  const draft: ComposerDraftState = {
    rawText,
    pendingFiles: [],
    replyTarget: null,
    sandboxMode: 'auto',
  };

  return draft;
}

interface ControllerOpts {
  activeChannel?: string;
  onToast?: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
  onLoadChannelData?: (opts?: {
    skipScroll?: boolean;
    forceScrollBottom?: boolean;
  }) => Promise<void>;
  onScrollToBottom?: () => void;
}

function makeController(overrides: ControllerOpts = {}) {
  const s = createInitialChatViewState();
  s.activeChannel = overrides.activeChannel ?? 'general';
  const maps = createChatRuntimeMaps();
  const clearCalls: string[] = [];

  const ctrl = createChatSendController(s, maps, {
    getTopicByID: () => new Map(),
    clearComposerAfterSend: () => {
      clearCalls.push('afterSend');
    },
    clearComposerReplyAndInput: () => {
      clearCalls.push('replyAndInput');
    },
    acquireQuickLocation: () => Promise.resolve(null),
    hasComposer: () => true,
    onScrollToBottom: overrides.onScrollToBottom ?? (() => undefined),
    onTick: () => Promise.resolve(),
    onLoadChannelData: overrides.onLoadChannelData ?? (() => Promise.resolve()),
    onMergeTopics: () => Promise.resolve(),
    onToast: overrides.onToast ?? (() => undefined),
  });

  return { s, maps, ctrl, clearCalls };
}

describe('widget slash-command blocking & send guards', () => {
  it('blocks /grant and /revoke directives in widgetBridgeTheme', () => {
    expect(classifyWidgetAction('/grant vault once')).toEqual({
      kind: 'block',
      directive: '/grant',
    });
    expect(classifyWidgetAction('/revoke')).toEqual({
      kind: 'block',
      directive: '/revoke',
    });
    expect(classifyWidgetAction('/auto-approve all')).toEqual({
      kind: 'block',
      directive: '/auto-approve',
    });
    expect(classifyWidgetAction('/yolo')).toEqual({
      kind: 'block',
      directive: '/yolo',
    });
    expect(classifyWidgetAction('/merge t1 t2')).toEqual({
      kind: 'confirm',
      action: '/merge t1 t2',
    });
  });

  it('skips client slash handling when triggered via widgetAction, widgetOrigin, or non-composer origin', async () => {
    const grantPosts: JsonObject[] = [];
    const grantDeletes: string[] = [];
    const sentMessages: JsonObject[] = [];

    testServer.use(
      http.post('/v1/assistant/channels/:ch/auth-grant', async ({ request }) => {
        const parsed = parseJsonObject(await request.text());

        if (parsed) {
          grantPosts.push(parsed);
        }

        return HttpResponse.json({ ok: true });
      }),
      http.delete('/v1/assistant/channels/:ch/auth-grant', ({ request }) => {
        grantDeletes.push(request.url);

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/assistant/messages', async ({ request }) => {
        const parsed = parseJsonObject(await request.text());

        if (parsed) {
          sentMessages.push(parsed);
        }

        return HttpResponse.json({
          event_seq: sentMessages.length,
          message: {
            id: 500 + sentMessages.length,
            channel_id: getStringProp(parsed, 'channel', 'general'),
            role: 'user',
            content: getStringProp(parsed, 'content'),
            created_at: '2026-12-11T10:00:00Z',
          },
        });
      })
    );

    const { ctrl } = makeController();

    const actionMeta: WidgetActionSelection = {
      message_id: 42,
      widget_index: 0,
      label: 'Grant access',
    };

    await ctrl.sendChatDraft(null, '/grant vault once', actionMeta);
    expect(grantPosts).toHaveLength(0);
    expect(sentMessages).toHaveLength(1);
    expect(sentMessages[0].content).toBe('/grant vault once');

    await ctrl.sendChatDraft(makeComposerDraft('/revoke'), undefined, undefined, {
      widgetOrigin: true,
    });
    expect(grantDeletes).toHaveLength(0);
    expect(sentMessages).toHaveLength(2);
    expect(sentMessages[1].content).toBe('/revoke');

    await ctrl.sendChatDraft(null, '/grant vault once');
    expect(grantPosts).toHaveLength(0);
    expect(sentMessages).toHaveLength(3);

    await ctrl.sendChatDraft(makeComposerDraft('/grant 15m vault read'));
    expect(grantPosts).toHaveLength(1);
    expect(grantPosts[0].mode).toBe('ttl_15m');
    expect(sentMessages).toHaveLength(3);
  });
});

describe('cross-channel optimistic send & confirmed message filtering', () => {
  it('passes AbortSignal on send and ignores responses after channel switch', async () => {
    let seenSignal: AbortSignal | null = null;
    let markStarted: () => void = () => undefined;

    const requestStarted = new Promise<void>((resolve) => {
      markStarted = resolve;
    });

    let finishResponse: () => void = () => undefined;

    const responseGate = new Promise<void>((resolve) => {
      finishResponse = resolve;
    });

    let reloadCount = 0;
    let scrollCount = 0;
    const toasts: string[] = [];

    testServer.use(
      http.post('/v1/assistant/messages', async ({ request }) => {
        seenSignal = request.signal;
        markStarted();
        await responseGate;

        return HttpResponse.json({
          event_seq: 99,
          message: {
            id: 999,
            channel_id: 'ch-a',
            role: 'user',
            content: 'hello ch-a',
            created_at: '2026-12-11T10:00:00Z',
          },
        });
      })
    );

    const { s, maps, ctrl } = makeController({
      activeChannel: 'ch-a',
      onLoadChannelData: () => {
        reloadCount += 1;

        return Promise.resolve();
      },
      onScrollToBottom: () => {
        scrollCount += 1;
      },
      onToast: (msg) => {
        toasts.push(msg);
      },
    });

    maps.routeAbort = new AbortController();

    const sendPromise = ctrl.sendChatDraft(makeComposerDraft('hello ch-a'));
    await requestStarted;

    expect(seenSignal).toBeTruthy();

    s.activeChannel = 'ch-b';
    const scrollBefore = scrollCount;
    finishResponse();
    await sendPromise;

    expect(reloadCount).toBe(0);
    expect(scrollCount).toBe(scrollBefore);
    expect(maps.recentMessageUpserts.size).toBe(0);
    expect(toasts).toHaveLength(0);

    s.activeChannel = 'ch-c';
    const ctrlC = new AbortController();
    maps.routeAbort = ctrlC;
    let fetchAttempted = false;

    testServer.use(
      http.post('/v1/assistant/messages', () => {
        fetchAttempted = true;

        return HttpResponse.json({ message: { id: 1000, channel_id: 'ch-c' } });
      })
    );

    ctrlC.abort();
    await ctrl.sendChatDraft(makeComposerDraft('aborted early'));
    expect(fetchAttempted).toBe(false);
  });

  it('filters confirmedMsgs and optimistic messages by channel_id when merging', () => {
    const chAMsg: ChatMessage = {
      id: 10,
      channel_id: 'ch-a',
      role: 'user',
      content: 'From channel A',
      created_at: '2026-12-11T10:00:00Z',
    };

    const chBMsg: ChatMessage = {
      id: 20,
      channel_id: 'ch-b',
      role: 'user',
      content: 'From channel B',
      created_at: '2026-12-11T10:01:00Z',
    };

    const mergedDirect = mergeChatMessages([], [], [chAMsg, chBMsg], '', 'ch-b');
    expect(mergedDirect.map((m) => m.id)).toEqual([20]);

    const optA: ChatMessage = {
      ...chAMsg,
      id: 0,
      _clientID: 'opt-a',
      _sendState: 'pending',
    };

    const optB: ChatMessage = {
      ...chBMsg,
      id: 0,
      _clientID: 'opt-b',
      _sendState: 'pending',
    };

    const renderedB = buildMergedMessages([], [optA, optB], '', 'ch-b');
    expect(renderedB.map((m) => m._clientID)).toEqual(['opt-b']);
  });

  it('hides done and archived topic messages from All messages view while keeping them focused or in #events', () => {
    const ongoingMsg: ChatMessage = {
      id: 1,
      channel_id: 'general',
      topic_id: 'top-ongoing',
      role: 'user',
      content: 'Ongoing message',
      created_at: '2026-12-11T10:00:00Z',
    };

    const doneMsg: ChatMessage = {
      id: 2,
      channel_id: 'general',
      topic_id: 'top-done',
      role: 'user',
      content: 'Done message',
      created_at: '2026-12-11T10:01:00Z',
    };

    const archivedMsg: ChatMessage = {
      id: 3,
      channel_id: 'general',
      topic_id: 'top-archived',
      role: 'user',
      content: 'Archived message',
      created_at: '2026-12-11T10:02:00Z',
    };

    const topicMap = new Map([
      [
        'top-ongoing',
        {
          id: 'top-ongoing',
          channel_id: 'general',
          slug: 'open',
          title: 'Open',
          status: 'ongoing',
        },
      ],
      [
        'top-done',
        { id: 'top-done', channel_id: 'general', slug: 'done', title: 'Done', status: 'done' },
      ],
      [
        'top-archived',
        {
          id: 'top-archived',
          channel_id: 'general',
          slug: 'arch',
          title: 'Arch',
          status: 'archived',
        },
      ],
    ]);

    const allView = buildMergedMessages(
      [ongoingMsg, doneMsg, archivedMsg],
      [],
      '',
      'general',
      topicMap
    );

    expect(allView.map((m) => m.id)).toEqual([1]);

    const focusedDone = buildMergedMessages(
      [ongoingMsg, doneMsg],
      [],
      'top-done',
      'general',
      topicMap
    );

    expect(focusedDone.map((m) => m.id)).toContain(2);

    const eventsView = buildMergedMessages([ongoingMsg, doneMsg], [], '', 'events', topicMap);

    expect(eventsView.map((m) => m.id)).toEqual([1, 2]);
  });
});
