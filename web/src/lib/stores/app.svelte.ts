import type { Component } from 'svelte';
import {
  ApiError,
  api,
  copyToClipboard,
  sendReadReceipt as rawSendReadReceipt,
  resolveRouteSection,
  shouldSkipAutoRefresh,
  syncWebPresence,
} from '../api';
import { getNumberProp, type JsonObject, readErrorMessage } from '../decode';
import { isAssistantAvailable } from '../layers';
import { reconcileValue } from '../reconcile';
import type { CallerInfo, ModalOptions, OverviewData } from '../types';
import {
  computeChatBadgeCount,
  computeOverviewBadgeCount,
  getActiveWebPushSubscription,
  installAppLifecycle,
  installAutoRefreshInterval,
  isAlertsPermissionActive,
  type PresenceHeartbeatHandle,
  postWebPresence,
  startPresenceHeartbeat,
  syncNavigatorAppBadge,
  toggleBrowserAlertsState,
  triggerInstallPrompt,
} from './appPush';
import {
  type AssistantSseClient,
  createAssistantSseClient,
  createSseHostCallbacks,
} from './appSse';
import {
  applyModalConfirmResolution,
  type BeforeInstallPromptEvent,
  canRunAutoRefresh,
  createComponentModalDescriptor,
  createConfirmModalEntry,
  cycleSavedThemePreference,
  focusElementAfterTick,
  isRouteTransitionNeeded,
  type ModalDescriptor,
  NAV_ITEMS,
  type NavItem,
  parseHash,
  resolveRouteTransition,
  resolveSavedThemeState,
  SSE_EVENT_TYPES,
  type SseStatus,
  syncDocumentChatState,
  type ThemeMode,
  type ToastItem,
  type ToastKind,
} from './appTypes';
import { installAppUpdates } from './appUpdates';

export {
  type ModalDescriptor,
  NAV_ITEMS,
  type NavItem,
  parseHash,
  SSE_EVENT_TYPES,
  type SseStatus,
  type ThemeMode,
  type ToastItem,
  type ToastKind,
};

class AppStore {
  overview = $state<OverviewData | null>(null);
  caller = $state<CallerInfo | null>(null);
  isAdmin = $state(false);
  route = $state('overview');
  subRoute = $state('');
  routeEpoch = $state(0);
  refreshEpoch = $state(0);
  activeChatChannel = $state('');
  activeChatTopic = $state('');
  sseStatus = $state<SseStatus>('disconnected');
  editing = $state(false);
  offline = $state(false);
  updateReady = $state(false);
  refreshingApp = $state(false);
  private updates: ReturnType<typeof installAppUpdates> | null = null;
  loadError = $state('');
  themeMode = $state<ThemeMode>('auto');
  resolvedTheme = $state<'light' | 'dark'>('light');
  refreshMs = $state(15_000);
  alertsActive = $state(false);
  webPushSubscribed = $state(false);
  installPrompt = $state<BeforeInstallPromptEvent | null>(null);
  drawerOpen = $state(false);
  controlsOpen = $state(false);
  toasts = $state<ToastItem[]>([]);
  modalStack = $state<ModalDescriptor[]>([]);

  get activeModal() {
    return this.modalStack.length > 0 ? this.modalStack[this.modalStack.length - 1] : null;
  }

  get modalOpen() {
    return this.modalStack.length > 0;
  }

  private nextToastID = 1;
  private toastTimers = new Map<number, ReturnType<typeof setTimeout>>();
  private lastFocusedEl: HTMLElement | null = null;
  private refreshTimer: ReturnType<typeof setInterval> | null = null;
  private assistantSseClient: AssistantSseClient | null = null;
  private presenceHandle: PresenceHeartbeatHandle | null = null;
  private overviewBadgeTimer: ReturnType<typeof setTimeout> | null = null;
  private overviewBadgeSeq = 0;
  private refreshSeq = 0;
  private refreshInFlight = false;
  private lastBadgeCount = -1;
  private routeCleanups: (() => void)[] = [];
  private routeAbortController = new AbortController();
  private routeSignal = $state.raw<AbortSignal>(this.routeAbortController.signal);
  lastNonFatalError = '';

  get currentSignal() {
    return this.routeSignal;
  }

  toast(message: string, kind: ToastKind = 'info') {
    const text = message.trim();

    if (!text) {
      return;
    }

    while (this.toasts.length >= 3) {
      this.dismissToast(this.toasts[0].id);
    }

    const id = this.nextToastID++;
    this.toasts = [...this.toasts, { id, message: text, kind }];
    this.toastTimers.set(
      id,
      setTimeout(() => this.dismissToast(id), kind === 'error' ? 5000 : 4000)
    );
  }

  dismissToast(id: number) {
    const t = this.toastTimers.get(id);

    if (t) {
      clearTimeout(t);
      this.toastTimers.delete(id);
    }

    this.toasts = this.toasts.filter((x) => x.id !== id);
  }

  async copyText(text: string) {
    const ok = await copyToClipboard(text);
    this.toast(
      ok ? 'Copied to clipboard' : 'Copy failed — select and copy manually',
      ok ? 'ok' : 'warn'
    );

    return ok;
  }

  private captureFocusedElement() {
    if (
      !this.modalOpen &&
      typeof document !== 'undefined' &&
      document.activeElement instanceof HTMLElement
    ) {
      this.lastFocusedEl = document.activeElement;
    }
  }

  private restoreFocusedIfEmpty() {
    if (this.modalStack.length === 0) {
      const el = this.lastFocusedEl;
      this.lastFocusedEl = null;
      focusElementAfterTick(el);
    }
  }

  openModal<TProps extends Record<never, never>>(
    title: string,
    component: Component<TProps>,
    props?: TProps,
    opts: ModalOptions = {}
  ) {
    this.captureFocusedElement();
    const displaced = this.modalStack.slice();
    this.modalStack = [createComponentModalDescriptor(title, component, props, opts)];

    for (const item of displaced.reverse()) {
      if (item.confirmMessage) {
        item.onConfirmResolve?.(false);
      }

      item.onClose?.();
    }
  }

  closeModal(runOnClose = true) {
    if (this.modalStack.length === 0) {
      return;
    }

    const top = this.modalStack[this.modalStack.length - 1];
    this.modalStack = this.modalStack.slice(0, -1);

    if (top.confirmMessage) {
      top.onConfirmResolve?.(false);
    }

    if (runOnClose) {
      top.onClose?.();
    }

    this.restoreFocusedIfEmpty();
  }

  confirmDialog(title: string, message: string, confirmLabel = 'Confirm', danger = false) {
    this.captureFocusedElement();
    const { descriptor, promise } = createConfirmModalEntry(title, message, confirmLabel, danger);
    this.modalStack = [...this.modalStack, descriptor];

    return promise;
  }

  private executeConfirmModal(accepted: boolean) {
    this.modalStack = applyModalConfirmResolution(this.modalStack, accepted);
    this.restoreFocusedIfEmpty();
  }

  resolveConfirm(accepted: boolean) {
    if (this.activeModal?.confirmMessage) {
      this.executeConfirmModal(accepted);
    }
  }

  registerRouteCleanup(fn: () => void) {
    this.routeCleanups.push(fn);

    return () => {
      this.routeCleanups = this.routeCleanups.filter((f) => f !== fn);
    };
  }

  private runRouteCleanups() {
    const fns = this.routeCleanups.slice();
    this.routeCleanups = [];

    for (const fn of fns) {
      try {
        fn();
      } catch (err) {
        this.lastNonFatalError = readErrorMessage(err);
      }
    }
  }

  applySavedTheme() {
    const state = resolveSavedThemeState();

    if (state) {
      this.themeMode = state.mode;
      this.resolvedTheme = state.resolved;
    }
  }

  toggleTheme() {
    if (cycleSavedThemePreference()) {
      this.applySavedTheme();
    }
  }

  updateAlertsState() {
    this.alertsActive = isAlertsPermissionActive();

    if (!this.alertsActive) {
      this.webPushSubscribed = false;

      return;
    }

    void getActiveWebPushSubscription().then((sub) => {
      this.webPushSubscribed = Boolean(sub);
    });
  }

  toggleAlerts() {
    return toggleBrowserAlertsState(
      this.alertsActive,
      (msg, kind) => this.toast(msg, kind),
      () => this.updateAlertsState(),
      (subscribed) => {
        this.webPushSubscribed = subscribed;
      }
    );
  }

  async promptInstall() {
    this.installPrompt = await triggerInstallPrompt(this.installPrompt, (msg) => {
      this.lastNonFatalError = msg;
    });
  }

  setAutoRefresh(ms: number) {
    this.refreshMs = ms;
    this.refreshTimer = installAutoRefreshInterval(ms, this.refreshTimer, () => {
      const { section: hashSection, sub } = parseHash();
      const section = resolveRouteSection(hashSection, this.route, this.isAdmin);
      const skip = shouldSkipAutoRefresh(section, sub);

      if (canRunAutoRefresh(Boolean(this.overview), this.modalOpen, this.editing, skip)) {
        void this.refresh({ background: true });
      }
    });
  }

  navigate(hash: string) {
    this.controlsOpen = false;
    this.drawerOpen = false;

    if (typeof window === 'undefined') {
      return;
    }

    if (window.location.hash === hash) {
      this.applyHashRoute();
    } else {
      window.location.hash = hash;
    }
  }

  chatBadgeCount(ov: OverviewData | null = this.overview) {
    return computeChatBadgeCount(ov);
  }

  syncOverviewBadgeCount() {
    if (typeof navigator === 'undefined') {
      return;
    }

    const count = computeOverviewBadgeCount(this.overview);

    if (count === this.lastBadgeCount) {
      return;
    }

    this.lastBadgeCount = count;
    void syncNavigatorAppBadge(count, (msg) => {
      this.lastNonFatalError = msg;
    });
  }

  private applyOverviewSnapshot(ov: OverviewData) {
    this.overview = reconcileValue(this.overview, ov);
    this.caller = reconcileValue(this.caller, ov.caller);
    this.isAdmin = Boolean(ov.caller.is_admin);
  }

  private async runOverviewBadgeRefresh() {
    const seq = ++this.overviewBadgeSeq;

    try {
      const ov = await api<OverviewData>('GET', '/v1/overview');

      if (seq !== this.overviewBadgeSeq) {
        return;
      }

      this.applyOverviewSnapshot(ov);
      this.syncOverviewBadgeCount();
      window.dispatchEvent(new CustomEvent('fleet-overview-updated', { detail: ov }));
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }
  }

  scheduleOverviewBadgeRefresh() {
    if (this.overviewBadgeTimer) {
      return;
    }

    this.overviewBadgeTimer = setTimeout(() => {
      this.overviewBadgeTimer = null;
      void this.runOverviewBadgeRefresh();
    }, 400);
  }

  applyHashRoute() {
    this.controlsOpen = false;
    this.routeAbortController.abort();
    this.routeAbortController = new AbortController();
    this.routeSignal = this.routeAbortController.signal;
    this.runRouteCleanups();

    const assistantReady = !this.overview || isAssistantAvailable(this.overview);
    const { section, sub, deniedAdmin } = resolveRouteTransition(this.isAdmin, assistantReady);

    if (deniedAdmin) {
      this.toast('Admin device required for that view', 'warn');
    }

    this.route = section;
    this.subRoute = sub;
    this.editing = false;
    this.routeEpoch += 1;

    const isChat = section === 'chat';

    if (syncDocumentChatState(isChat) && !isChat) {
      this.activeChatChannel = '';
      this.activeChatTopic = '';
    }

    syncWebPresence();
  }

  private commitRefreshSuccess(ov: OverviewData) {
    const hadOverview = this.overview !== null;
    const prevAdmin = this.isAdmin;
    this.offline = typeof navigator !== 'undefined' && !navigator.onLine;
    this.loadError = '';
    this.applyOverviewSnapshot(ov);
    this.updateAlertsState();
    this.syncOverviewBadgeCount();

    if (isAssistantAvailable(ov)) {
      this.ensureAssistantSSE();
    } else {
      this.assistantSseClient?.disconnect();
      this.assistantSseClient = null;
      this.sseStatus = 'disconnected';
    }

    if (isRouteTransitionNeeded(hadOverview, prevAdmin, this.isAdmin, this.route, this.subRoute)) {
      this.applyHashRoute();
    } else {
      this.refreshEpoch += 1;
    }
  }

  async refresh(opts: { background?: boolean } = {}) {
    if (opts.background && this.refreshInFlight) {
      return;
    }

    const seq = ++this.refreshSeq;
    this.refreshInFlight = true;

    try {
      const ov = await api<OverviewData>('GET', '/v1/overview');

      if (seq === this.refreshSeq) {
        this.commitRefreshSuccess(ov);
      }
    } catch (err) {
      if (seq === this.refreshSeq) {
        const apiErr = err instanceof ApiError ? err : null;
        this.offline =
          apiErr?.status === 503 || (typeof navigator !== 'undefined' && !navigator.onLine);
        this.loadError = readErrorMessage(err);
      }
    } finally {
      if (seq === this.refreshSeq) {
        this.refreshInFlight = false;
      }
    }
  }

  reportWebPresence(visible: boolean) {
    if (!this.isAdmin || typeof fetch === 'undefined') {
      return;
    }

    void postWebPresence({
      visible,
      route: this.route,
      activeChatChannel: this.activeChatChannel,
      activeChatTopic: this.activeChatTopic,
      onError: (msg) => {
        this.lastNonFatalError = msg;
      },
    });
  }

  ensurePresenceHeartbeat() {
    if (!this.presenceHandle) {
      this.presenceHandle = startPresenceHeartbeat({
        getSseStatus: () => this.sseStatus,
        reportPresence: (visible) => this.reportWebPresence(visible),
      });
    }
  }

  dispatchSSE(type: string, payload: JsonObject) {
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('fleet-sse', { detail: { type, payload } }));
    }
  }

  ensureAssistantSSE() {
    if (!this.assistantSseClient) {
      this.assistantSseClient = createAssistantSseClient(createSseHostCallbacks(this));
    }

    this.assistantSseClient.connect();
  }

  handleOnline(preserveForm = false) {
    this.offline = false;
    this.assistantSseClient?.reconnect();

    if (
      this.overview &&
      (preserveForm || this.editing || this.modalOpen || this.route === 'chat')
    ) {
      this.scheduleOverviewBadgeRefresh();

      if (this.route === 'chat') {
        window.dispatchEvent(new CustomEvent('fleet-online'));
      }

      return;
    }

    void this.refresh({ background: true });
  }

  refreshApp() {
    this.drawerOpen = false;
    this.controlsOpen = false;
    void this.updates?.refresh();
  }

  recoverChunkLoad() {
    return this.updates?.recoverChunkLoad() ?? Promise.resolve(false);
  }

  cleanupTimers() {
    this.updates?.destroy();
    this.updates = null;

    if (this.refreshTimer) {
      clearInterval(this.refreshTimer);
      this.refreshTimer = null;
    }

    this.presenceHandle?.cleanup();
    this.presenceHandle = null;
    this.assistantSseClient?.disconnect();
    this.assistantSseClient = null;
    this.overviewBadgeSeq += 1;

    if (this.overviewBadgeTimer) {
      clearTimeout(this.overviewBadgeTimer);
      this.overviewBadgeTimer = null;
    }

    for (const timer of this.toastTimers.values()) {
      clearTimeout(timer);
    }

    this.toastTimers.clear();
    this.routeAbortController.abort();
    this.routeAbortController = new AbortController();
    this.routeSignal = this.routeAbortController.signal;
    this.runRouteCleanups();
  }

  init() {
    this.updates = installAppUpdates(this);

    return installAppLifecycle(this);
  }
}

export const appStore = new AppStore();

export function sendReadReceipt(input: Parameters<typeof rawSendReadReceipt>[0]) {
  return rawSendReadReceipt(input, appStore.isAdmin);
}

export function getUnreadCountProp(obj: JsonObject | null | undefined, key: string) {
  return getNumberProp(obj, key);
}
