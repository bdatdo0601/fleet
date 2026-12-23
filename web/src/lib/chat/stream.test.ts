import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp } from '../decode';
import { handleSSEFrame, type SseHostCallbacks } from '../stores/appSse';
import type { SseStatus } from '../stores/appTypes';
import type { ChatMessage } from '../types';
import { createInitialChatViewState } from './chatActions';
import { createChatRuntimeMaps } from './chatHelpers';
import { mergeLoadedMessagesWithUpserts, upsertLoadedMessage } from './messageSync';
import { createChatStreamController, formatStreamTriggerInfo } from './stream';
import type { StreamEntrySnapshot } from './streamTypes';

function createControllerHarness({ initialStreamStatus = 'live' } = {}) {
  let loadCalls = 0;
  let grantCalls = 0;
  const createdMsgs: { msg: ChatMessage; seq: number }[] = [];
  const topicUpdates: string[] = [];
  const approvalEvents: string[] = [];

  const ctrl = createChatStreamController({
    activeChannel: 'general',
    initialStreamStatus,
    listenWindow: false,
    api: () => Promise.resolve({}),
    getFocusedTopicID: () => '',
    loadChannelData: () => {
      loadCalls += 1;

      return Promise.resolve();
    },
    refreshAllTopics: () => Promise.resolve(),
    onMessageCreated: (msg, seq) => {
      createdMsgs.push({ msg, seq });
    },
    onTopicsUpdated: (topic) => {
      if (topic?.id) {
        topicUpdates.push(topic.id);
      }
    },
    onGrantUpdated: () => {
      grantCalls += 1;
    },
    onApprovalCreated: (apr) => {
      const aprID = getStringProp(apr, 'id');

      if (aprID) {
        approvalEvents.push(aprID);
      }
    },
    onDismissPendingApproval: () => true,
  });

  return {
    ctrl,
    getLoadCalls: () => loadCalls,
    getGrantCalls: () => grantCalls,
    createdMsgs,
    topicUpdates,
    approvalEvents,
  };
}

describe('clean-slate stream state & SSE race regressions', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('ignores stale server snapshots below entry.lastSeq and keeps recent upserts', () => {
    const { ctrl } = createControllerHarness();

    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 10,
        run_id: 'ev-10',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { run_id: 'ev-10', phase: 'thinking', model: 'anthropic/claude-sonnet-5.5' },
      },
    });
    ctrl.handleSSE({
      type: 'run.tool',
      payload: {
        seq: 11,
        run_id: 'ev-10',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { state: 'start', call_id: 'tc-1', name: 'vault_search', summary: 'q="fix"' },
      },
    });
    ctrl.handleSSE({
      type: 'run.delta',
      payload: {
        seq: 12,
        run_id: 'ev-10',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { kind: 'text', delta: 'partial' },
      },
    });

    ctrl.syncServerActiveRuns([], 9);
    ctrl.syncServerActiveRuns(
      [{ run_id: 'ev-10', topic_id: 'top-1', phase: 'thinking', active_tools: [] }],
      9
    );

    const streams = ctrl.getStreams();
    expect(streams).toHaveLength(1);
    expect(streams[0].key).toBe('ev-10');
    expect(streams[0].text).toBe('partial');

    const activeTools = streams[0].run.active_tools;
    expect(activeTools).toHaveLength(1);
    expect(activeTools[0].call_id).toBe('tc-1');

    const s = createInitialChatViewState();
    const maps = createChatRuntimeMaps();

    const msg: ChatMessage = {
      id: 99,
      role: 'assistant',
      channel_id: 'general',
      topic_id: 'top-1',
      content: 'Just arrived',
    };

    upsertLoadedMessage(s, maps, msg, 12);

    const staleMerge = mergeLoadedMessagesWithUpserts(s, maps, [], 9, 1);
    expect(staleMerge.mergedLoaded.map((m) => m.id)).toEqual([99]);
    expect(maps.recentMessageUpserts.has(99)).toBe(true);

    const caughtUpMerge = mergeLoadedMessagesWithUpserts(s, maps, [], 12, 2);
    expect(caughtUpMerge.mergedLoaded).toHaveLength(0);
    expect(maps.recentMessageUpserts.has(99)).toBe(false);
    ctrl.destroy();
  });

  it('preserves routing visibility across topic_id migration on immutable run_id', () => {
    vi.useFakeTimers();
    const { ctrl } = createControllerHarness();

    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 20,
        run_id: 'ev-20',
        channel_id: 'general',
        topic_id: '',
        data: { run_id: 'ev-20', phase: 'routing' },
      },
    });

    expect(ctrl.getStreams()[0].visible).toBe(false);
    vi.advanceTimersByTime(400);
    expect(ctrl.getStreams()[0].routingRevealed).toBe(true);
    expect(ctrl.getStreams()[0].visible).toBe(true);

    ctrl.handleSSE({
      type: 'run.updated',
      payload: {
        seq: 21,
        run_id: 'ev-20',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { run_id: 'ev-20', topic_id: 'top-1', phase: 'routing' },
      },
    });

    const streams = ctrl.getStreams();
    expect(streams).toHaveLength(1);
    expect(streams[0].key).toBe('ev-20');
    expect(streams[0].run.topic_id).toBe('top-1');
    expect(streams[0].routingRevealed).toBe(true);
    expect(streams[0].visible).toBe(true);
    ctrl.destroy();
  });

  it('keeps active runs intact across non-terminal events', () => {
    const { ctrl, getLoadCalls, getGrantCalls, topicUpdates, approvalEvents } =
      createControllerHarness();

    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 30,
        run_id: 'ev-30',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { run_id: 'ev-30', phase: 'thinking' },
      },
    });

    ctrl.handleSSE({
      type: 'grant_updated',
      payload: { seq: 31, channel_id: 'general', topic_id: 'top-1', data: {} },
    });
    ctrl.handleSSE({
      type: 'approval',
      payload: {
        seq: 32,
        channel_id: 'general',
        topic_id: 'top-1',
        data: { id: 'apr-1', tool_name: 'host_write_file' },
      },
    });
    ctrl.handleSSE({
      type: 'approval_decided',
      payload: { seq: 33, channel_id: 'general', topic_id: 'top-1', data: { id: 'apr-1' } },
    });
    ctrl.handleSSE({
      type: 'topics_updated',
      payload: {
        seq: 34,
        channel_id: 'general',
        topic_id: 'top-1',
        data: { id: 'top-1', title: 'Updated topic' },
      },
    });
    ctrl.handleSSE({
      type: 'message.created',
      payload: {
        seq: 35,
        channel_id: 'general',
        topic_id: '',
        data: { id: 101, role: 'assistant', channel_id: 'general', topic_id: '', content: 'Note' },
      },
    });

    expect(ctrl.getStreams().map((s) => s.key)).toEqual(['ev-30']);
    expect(getGrantCalls()).toBe(1);
    expect(approvalEvents).toEqual(['apr-1']);
    expect(topicUpdates).toEqual(['top-1']);
    expect(getLoadCalls()).toBe(0);
    ctrl.destroy();
  });

  it('hands off final message atomically on run.ended and blocks stale snapshot resurrection', () => {
    const { ctrl, getLoadCalls, createdMsgs, topicUpdates } = createControllerHarness();

    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 40,
        run_id: 'ev-40',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { run_id: 'ev-40', phase: 'thinking' },
      },
    });
    ctrl.handleSSE({
      type: 'run.delta',
      payload: {
        seq: 41,
        run_id: 'ev-40',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { kind: 'text', delta: 'Streaming...' },
      },
    });
    ctrl.handleSSE({
      type: 'topics_updated',
      payload: {
        seq: 42,
        channel_id: 'general',
        topic_id: 'top-1',
        data: { id: 'top-1', status: 'idle' },
      },
    });
    ctrl.handleSSE({
      type: 'run.ended',
      payload: {
        seq: 43,
        run_id: 'ev-40',
        channel_id: 'general',
        topic_id: 'top-1',
        data: {
          status: 'completed',
          message: {
            id: 500,
            role: 'assistant',
            channel_id: 'general',
            topic_id: 'top-1',
            content: 'Done!',
          },
        },
      },
    });

    expect(createdMsgs).toHaveLength(1);
    expect(createdMsgs[0].seq).toBe(43);
    expect(createdMsgs[0].msg.id).toBe(500);
    expect(createdMsgs[0].msg.content).toBe('Done!');
    expect(topicUpdates).toEqual(['top-1']);
    expect(ctrl.getStreams()).toHaveLength(0);
    expect(getLoadCalls()).toBe(0);

    ctrl.syncServerActiveRuns([{ run_id: 'ev-40', topic_id: 'top-1', phase: 'thinking' }], 40);
    expect(ctrl.getStreams()).toHaveLength(0);
    ctrl.destroy();
  });

  it('reloads channel data when SSE reconnects before flipping status to live', () => {
    const { ctrl, getLoadCalls } = createControllerHarness({
      initialStreamStatus: 'reconnecting',
    });

    let sseStatus: SseStatus = 'reconnecting';
    const statusHistory: SseStatus[] = [];

    const host: SseHostCallbacks = {
      getIsAdmin: () => true,
      getRoute: () => 'chat',
      getActiveChatChannel: () => 'general',
      getAlertsActive: () => false,
      getWebPushSubscribed: () => false,
      getOverview: () => null,
      getSseStatus: () => sseStatus,
      setSseStatus: (next) => {
        sseStatus = next;
        statusHistory.push(next);
      },
      dispatchSSE: (type, payload) => ctrl.handleSSE({ type, payload }),
      toast: () => undefined,
      navigate: () => undefined,
      startPresenceHeartbeat: () => undefined,
      reportWebPresence: () => undefined,
      syncOverviewBadgeCount: () => undefined,
      scheduleOverviewBadgeRefresh: () => undefined,
      onNonFatalError: () => undefined,
    };

    handleSSEFrame(host, 'ready', { seq: 50 });

    expect(statusHistory).toEqual(['live']);
    expect(sseStatus).toBe('live');
    expect(getLoadCalls()).toBe(1);
    expect(ctrl.getStatus().title).toBe('Connected (live)');
    ctrl.destroy();
  });

  it('schedules channel resync reload when an SSE sequence gap is detected', () => {
    vi.useFakeTimers();
    const { ctrl, getLoadCalls } = createControllerHarness();

    ctrl.handleSSE({ type: 'ready', payload: { seq: 60 } });
    expect(getLoadCalls()).toBe(0);

    ctrl.handleSSE({
      type: 'run.started',
      payload: { seq: 61, run_id: 'ev-61', channel_id: 'general', data: { run_id: 'ev-61' } },
    });
    expect(getLoadCalls()).toBe(0);

    ctrl.handleSSE({
      type: 'run.delta',
      payload: {
        seq: 64,
        run_id: 'ev-61',
        channel_id: 'general',
        data: { kind: 'text', delta: 'Skipped 62 and 63' },
      },
    });

    vi.advanceTimersByTime(200);
    expect(getLoadCalls()).toBe(1);
    ctrl.destroy();
  });

  it('appends Steered note to active stream and decrements queuedCount on run.steered', () => {
    let latestStreams: StreamEntrySnapshot[] = [];
    let latestQueued = 0;
    let loadCalls = 0;

    const ctrl = createChatStreamController({
      activeChannel: 'general',
      initialStreamStatus: 'live',
      listenWindow: false,
      api: () => Promise.resolve({}),
      getFocusedTopicID: () => 'top-1',
      loadChannelData: () => {
        loadCalls += 1;

        return Promise.resolve();
      },
      onStreamsChange: (streams, queued) => {
        latestStreams = streams;
        latestQueued = queued;
      },
    });

    ctrl.setQueuedCount(2);
    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 1,
        run_id: 'ev-1',
        channel_id: 'general',
        topic_id: 'top-1',
        data: {
          run_id: 'ev-1',
          model: 'google/gemini-4-neon',
          topic_id: 'top-1',
          phase: 'thinking',
        },
      },
    });
    ctrl.handleSSE({
      type: 'run.tool',
      payload: {
        seq: 2,
        run_id: 'ev-1',
        channel_id: 'general',
        topic_id: 'top-1',
        data: { state: 'start', call_id: 'c1', name: 'vault_read', topic_id: 'top-1', round: 1 },
      },
    });

    ctrl.handleSSE({
      type: 'run.steered',
      payload: {
        seq: 3,
        run_id: 'ev-1',
        channel_id: 'general',
        topic_id: 'top-1',
        data: {
          topic_id: 'top-1',
          round: 1,
          count: 1,
          preview: 'focus on latency',
        },
      },
    });

    expect(latestQueued).toBe(1);
    expect(ctrl.getQueuedCount()).toBe(1);
    expect(loadCalls).toBe(0);
    expect(latestStreams).toHaveLength(1);
    expect(latestStreams[0]?.notes).toEqual(['Steered: focus on latency']);
    expect(latestStreams[0]?.run.phase).toBe('thinking');

    ctrl.destroy();
  });

  it('ignores silent worker runs over SSE and snapshots and suppresses error toasts', () => {
    const toasts: string[] = [];

    const ctrl = createChatStreamController({
      activeChannel: 'general',
      initialStreamStatus: 'live',
      listenWindow: false,
      api: () => Promise.resolve({}),
      getFocusedTopicID: () => '',
      loadChannelData: () => Promise.resolve(),
      onToast: (msg) => toasts.push(msg),
    });

    ctrl.syncServerActiveRuns(
      [
        {
          run_id: 'ev-silent-snap',
          source: 'briefing_recheck',
          visibility: 'silent',
          phase: 'thinking',
        },
      ],
      1
    );
    expect(ctrl.getStreams()).toHaveLength(0);

    ctrl.handleSSE({
      type: 'run.started',
      payload: {
        seq: 2,
        run_id: 'ev-silent-1',
        channel_id: 'general',
        data: {
          run_id: 'ev-silent-1',
          source: 'briefing_synthesize',
          visibility: 'silent',
          phase: 'thinking',
        },
      },
    });
    ctrl.handleSSE({
      type: 'run.delta',
      payload: {
        seq: 3,
        run_id: 'ev-silent-1',
        channel_id: 'general',
        data: { kind: 'reasoning', delta: 'Hidden thought' },
      },
    });
    ctrl.handleSSE({
      type: 'run.tool',
      payload: {
        seq: 4,
        run_id: 'ev-silent-1',
        channel_id: 'general',
        data: { state: 'start', call_id: 'c1', name: 'vault_read' },
      },
    });
    expect(ctrl.getStreams()).toHaveLength(0);

    ctrl.handleSSE({
      type: 'run.ended',
      payload: {
        seq: 5,
        run_id: 'ev-silent-1',
        channel_id: 'general',
        data: { status: 'error', error: 'silent failure', visibility: 'silent' },
      },
    });
    expect(ctrl.getStreams()).toHaveLength(0);
    expect(toasts).toEqual([]);
    ctrl.destroy();
  });

  it('formats trigger attribution for non-interactive runs', () => {
    expect(formatStreamTriggerInfo({ source: 'chat' })).toBeNull();
    expect(formatStreamTriggerInfo({ source: 'approval' })).toBeNull();
    expect(
      formatStreamTriggerInfo({
        source: 'event',
        trigger_source: 'triage_escalate',
        trigger_preview: 'CI failed on main',
      })
    ).toEqual({
      label: 'Triggered by Triage',
      preview: 'CI failed on main',
    });
    expect(
      formatStreamTriggerInfo({
        source: 'agent_watch',
        trigger_preview: 'worker exited',
      })
    ).toEqual({
      label: 'Triggered by Agent Watch',
      preview: 'worker exited',
    });
  });
});
