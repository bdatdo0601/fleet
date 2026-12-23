import { isUserActivelyViewing, sendReadReceipt as rawSendReadReceipt } from '../api';
import {
  getObjectProp,
  getStringProp,
  isNumber,
  type JsonObject,
  readJsonObject,
  readString,
  safeParseJsonObject,
} from '../decode';
import type { OverviewData } from '../types';
import { showBrowserAlert } from './appPush';
import { SSE_EVENT_TYPES, type SseStatus, type ToastKind } from './appTypes';

export interface SseHostCallbacks {
  getIsAdmin: () => boolean;
  getRoute: () => string;
  getActiveChatChannel: () => string;
  getAlertsActive: () => boolean;
  getWebPushSubscribed: () => boolean;
  getOverview: () => OverviewData | null;
  getSseStatus: () => SseStatus;
  setSseStatus: (status: SseStatus) => void;
  dispatchSSE: (type: string, payload: JsonObject) => void;
  toast: (message: string, kind: ToastKind) => void;
  navigate: (hash: string) => void;
  startPresenceHeartbeat: () => void;
  reportWebPresence: (visible: boolean) => void;
  syncOverviewBadgeCount: () => void;
  scheduleOverviewBadgeRefresh: () => void;
  onNonFatalError: (msg: string) => void;
}

function handleOutboxSSE(host: SseHostCallbacks, payload: JsonObject) {
  const it = getObjectProp(payload, 'data') ?? {};
  const ch = getStringProp(payload, 'channel_id') || getStringProp(it, 'channel_id') || 'general';

  if (ch === 'events') {
    return;
  }

  const notifyAction = getStringProp(it, 'notify_action').toLowerCase();
  const priority = getStringProp(it, 'priority').toLowerCase();

  if (
    notifyAction === 'silent' ||
    notifyAction === 'drop' ||
    notifyAction === 'defer' ||
    priority === 'low'
  ) {
    return;
  }

  const title = getStringProp(it, 'title') || `Assistant (#${ch})`;
  const body = getStringProp(it, 'body');

  if (!document.hidden) {
    host.toast(`${title}: ${body}`, priority === 'urgent' ? 'warn' : 'info');

    const idVal = it.id;

    if (isUserActivelyViewing() && isNumber(idVal)) {
      void rawSendReadReceipt({ channelID: ch, outboxIDs: [idVal] }, host.getIsAdmin());
    }
  } else {
    showBrowserAlert({
      alertsActive: host.getAlertsActive(),
      webPushSubscribed: host.getWebPushSubscribed(),
      title,
      body,
      channelID: ch,
      onNavigate: host.navigate,
      onError: host.onNonFatalError,
    });
  }
}

function notifyApprovalNeeded(
  host: SseHostCallbacks,
  ch: string,
  toolName: string,
  summary: string
) {
  const viewingChannel = host.getRoute() === 'chat' && host.getActiveChatChannel() === ch;

  if (toolName === 'frontier_escalation') {
    if (!(document.hidden || viewingChannel)) {
      host.toast(`Frontier check (#${ch}): ${summary || 'Approve model escalation?'}`, 'info');
    }

    return;
  }

  if (document.hidden) {
    showBrowserAlert({
      alertsActive: host.getAlertsActive(),
      webPushSubscribed: host.getWebPushSubscribed(),
      title: `Approval needed (#${ch})`,
      body: summary || toolName,
      channelID: ch,
      onNavigate: host.navigate,
      onError: host.onNonFatalError,
    });

    return;
  }

  if (!viewingChannel) {
    host.toast(`Approval needed (#${ch}): ${summary || toolName || 'tool'}`, 'warn');
  }
}

function handleApprovalSSE(host: SseHostCallbacks, payload: JsonObject) {
  const apr = getObjectProp(payload, 'data') ?? {};
  const ch = getStringProp(payload, 'channel_id') || getStringProp(apr, 'channel_id') || 'general';
  const overview = host.getOverview();

  if (ch !== 'events') {
    if (overview?.assistant) {
      overview.assistant.pending_approvals = (overview.assistant.pending_approvals || 0) + 1;
    }

    host.syncOverviewBadgeCount();
  }

  host.scheduleOverviewBadgeRefresh();

  if (ch === 'events') {
    return;
  }

  notifyApprovalNeeded(host, ch, getStringProp(apr, 'tool_name'), getStringProp(apr, 'summary'));
}

function handleApprovalDecidedSSE(host: SseHostCallbacks, payload: JsonObject) {
  const apr = getObjectProp(payload, 'data') ?? {};
  const ch = getStringProp(payload, 'channel_id') || getStringProp(apr, 'channel_id');
  const overview = host.getOverview();

  if (ch !== 'events') {
    if (overview?.assistant) {
      overview.assistant.pending_approvals = Math.max(
        0,
        (overview.assistant.pending_approvals || 0) - 1
      );
    }

    host.syncOverviewBadgeCount();
  }

  host.scheduleOverviewBadgeRefresh();
}

export function handleSSEFrame(host: SseHostCallbacks, evType: string, payload: JsonObject) {
  if (evType === 'ready') {
    const prev = host.getSseStatus();
    const reconnected = prev === 'reconnecting' || prev === 'disconnected';
    host.setSseStatus('live');
    host.dispatchSSE('status', { status: 'live' });
    host.startPresenceHeartbeat();
    host.reportWebPresence(!document.hidden);
    host.scheduleOverviewBadgeRefresh();
    host.dispatchSSE('ready', { ...payload, reconnected });

    return;
  } else if (evType === 'outbox') {
    handleOutboxSSE(host, payload);
  } else if (evType === 'approval') {
    handleApprovalSSE(host, payload);
  } else if (evType === 'approval_decided') {
    handleApprovalDecidedSSE(host, payload);
  } else if (
    evType === 'topics_updated' ||
    evType === 'attention_updated' ||
    evType === 'digest_updated' ||
    evType === 'briefing_updated' ||
    evType === 'session_owners_updated' ||
    evType === 'inbox_updated' ||
    evType === 'channel_reset' ||
    evType === 'timers_updated'
  ) {
    host.scheduleOverviewBadgeRefresh();
  }

  host.dispatchSSE(evType, payload);
}

export interface SseStoreAdapter {
  isAdmin: boolean;
  route: string;
  activeChatChannel: string;
  alertsActive: boolean;
  webPushSubscribed: boolean;
  overview: OverviewData | null;
  sseStatus: SseStatus;
  lastNonFatalError: string;
  dispatchSSE: (type: string, payload: JsonObject) => void;
  toast: (message: string, kind: ToastKind) => void;
  navigate: (hash: string) => void;
  ensurePresenceHeartbeat: () => void;
  reportWebPresence: (visible: boolean) => void;
  syncOverviewBadgeCount: () => void;
  scheduleOverviewBadgeRefresh: () => void;
}

export function createSseHostCallbacks(store: SseStoreAdapter) {
  return {
    getIsAdmin: () => store.isAdmin,
    getRoute: () => store.route,
    getActiveChatChannel: () => store.activeChatChannel,
    getAlertsActive: () => store.alertsActive,
    getWebPushSubscribed: () => store.webPushSubscribed,
    getOverview: () => store.overview,
    getSseStatus: () => store.sseStatus,
    setSseStatus: (status) => {
      store.sseStatus = status;
    },
    dispatchSSE: (type, payload) => store.dispatchSSE(type, payload),
    toast: (message, kind) => store.toast(message, kind),
    navigate: (hash) => store.navigate(hash),
    startPresenceHeartbeat: () => store.ensurePresenceHeartbeat(),
    reportWebPresence: (visible) => store.reportWebPresence(visible),
    syncOverviewBadgeCount: () => store.syncOverviewBadgeCount(),
    scheduleOverviewBadgeRefresh: () => store.scheduleOverviewBadgeRefresh(),
    onNonFatalError: (msg) => {
      store.lastNonFatalError = msg;
    },
  } satisfies SseHostCallbacks;
}

export const SSE_RECONNECT_BASE_MS = 1000;
export const SSE_RECONNECT_MAX_MS = 30_000;

export function computeSseBackoffMs(
  attempt: number,
  baseMs = SSE_RECONNECT_BASE_MS,
  maxMs = SSE_RECONNECT_MAX_MS
) {
  const exp = Math.max(0, Math.min(attempt, 10));

  return Math.min(maxMs, baseMs * 2 ** exp);
}

export interface BackoffEventSourceOptions {
  url: string;
  eventTypes: readonly string[];
  canConnect?: () => boolean;
  onStatus?: (status: SseStatus) => void;
  onOpen?: () => void;
  onEvent: (evType: string, ev: Event) => void;
}

export interface AssistantSseClient {
  connect: (resetBackoff?: boolean) => void;
  reconnect: () => void;
  disconnect: () => void;
  getEventSource: () => EventSource | null;
  getReconnectAttempt: () => number;
}

function parseSseEventPayload(ev: Event) {
  if (ev instanceof MessageEvent) {
    const rawData = readString(ev.data);

    if (rawData) {
      return safeParseJsonObject(rawData) ?? {};
    }
  }

  return {} satisfies JsonObject;
}

export function createBackoffEventSource(opts: BackoffEventSourceOptions) {
  let es: EventSource | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let attempt = 0;
  let inBackoff = false;
  let unbindListeners: (() => void) | null = null;

  const clearReconnectTimer = () => {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
  };

  const closeSource = () => {
    unbindListeners?.();
    unbindListeners = null;

    if (es) {
      es.close();
      es = null;
    }
  };

  const disconnect = () => {
    clearReconnectTimer();
    attempt = 0;
    inBackoff = false;
    closeSource();
    opts.onStatus?.('disconnected');
  };

  const scheduleReconnect = () => {
    clearReconnectTimer();

    if (opts.canConnect && !opts.canConnect()) {
      inBackoff = false;
      opts.onStatus?.('disconnected');

      return;
    }

    const delay = computeSseBackoffMs(attempt);
    attempt += 1;
    inBackoff = true;
    opts.onStatus?.('reconnecting');
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      connect(false);
    }, delay);
  };

  const connect = (resetBackoff = true) => {
    if (typeof EventSource === 'undefined') {
      inBackoff = false;
      opts.onStatus?.('disconnected');

      return;
    }

    if (opts.canConnect && !opts.canConnect()) {
      disconnect();

      return;
    }

    if (es && es.readyState !== EventSource.CLOSED) {
      return;
    }

    closeSource();
    clearReconnectTimer();

    if (resetBackoff) {
      attempt = 0;
      inBackoff = false;
    }

    opts.onStatus?.(inBackoff ? 'reconnecting' : 'connecting');

    const nextEs = new EventSource(opts.url);
    es = nextEs;

    const onOpen = () => {
      if (es === nextEs) {
        attempt = 0;
        inBackoff = false;
        opts.onOpen?.();
      }
    };

    const onError = () => {
      if (es !== nextEs) {
        return;
      }

      if (nextEs.readyState === EventSource.CLOSED) {
        closeSource();
        scheduleReconnect();

        return;
      }

      inBackoff = true;
      opts.onStatus?.('reconnecting');
    };

    const eventHandlers: [string, EventListener][] = [];
    nextEs.addEventListener('open', onOpen);
    nextEs.addEventListener('error', onError);

    for (const evType of opts.eventTypes) {
      const listener: EventListener = (ev: Event) => {
        if (es !== nextEs) {
          return;
        }

        attempt = 0;
        inBackoff = false;
        opts.onEvent(evType, ev);
      };

      eventHandlers.push([evType, listener]);
      nextEs.addEventListener(evType, listener);
    }

    unbindListeners = () => {
      nextEs.removeEventListener('open', onOpen);
      nextEs.removeEventListener('error', onError);

      for (const [evType, listener] of eventHandlers) {
        nextEs.removeEventListener(evType, listener);
      }
    };
  };

  const reconnect = () => {
    closeSource();
    connect(true);
  };

  return {
    connect,
    reconnect,
    disconnect,
    getEventSource: () => es,
    getReconnectAttempt: () => attempt,
  } satisfies AssistantSseClient;
}

export function createAssistantSseClient(host: SseHostCallbacks) {
  return createBackoffEventSource({
    url: '/v1/assistant/stream',
    eventTypes: SSE_EVENT_TYPES,
    canConnect: host.getIsAdmin,
    onStatus: (status) => {
      host.setSseStatus(status);

      if (status === 'reconnecting' || status === 'disconnected') {
        host.dispatchSSE('status', { status });
      }
    },
    onEvent: (evType, ev) => {
      handleSSEFrame(host, evType, parseSseEventPayload(ev));
    },
  });
}

export function subscribeFleetSSE(
  types: readonly string[],
  onMatch: (detail: JsonObject) => void,
  debounceMs = 0
) {
  if (typeof window === 'undefined') {
    return () => undefined;
  }

  const wanted = new Set(types);
  let timer: ReturnType<typeof setTimeout> | null = null;

  const onSSE = (ev: Event) => {
    if (!(ev instanceof CustomEvent)) {
      return;
    }

    const detail = readJsonObject(ev.detail);

    if (!detail) {
      return;
    }

    const evType = getStringProp(detail, 'type');

    if (!(evType && wanted.has(evType))) {
      return;
    }

    if (debounceMs > 0) {
      if (timer) {
        clearTimeout(timer);
      }

      timer = setTimeout(() => {
        timer = null;
        onMatch(detail);
      }, debounceMs);

      return;
    }

    onMatch(detail);
  };

  window.addEventListener('fleet-sse', onSSE);

  return () => {
    window.removeEventListener('fleet-sse', onSSE);

    if (timer) {
      clearTimeout(timer);
      timer = null;
    }
  };
}
