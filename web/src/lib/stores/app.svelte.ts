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
import type { CallerInfo, ModalOptions, OverviewData } from '../types';
import {
  clearTimerRefs,
  computeChatBadgeCount,
  computeOverviewBadgeCount,
  createLifecycleHost,
  installAppLifecycle,
  installAutoRefreshInterval,
  isAlertsPermissionActive,
  postWebPresence,
  startPresenceHeartbeat,
  syncNavigatorAppBadge,
  toggleBrowserAlertsState,
  triggerInstallPrompt,
} from './appPush';
import { connectAssistantSSE, createSseHostCallbacks } from './appSse';
import {
  applyModalConfirmResolution,
  type BeforeInstallPromptEvent,
  canRunAutoRefresh,
  createComponentModalDescriptor,
  createConfirmModalEntry,
  cycleSavedThemePreference,
  focusElementIfConnected,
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
  activeChatChannel = $state('');
  activeChatTopic = $state('');
  sseStatus = $state<SseStatus>('disconnected');
  editing = $state(false);
  offline = $state(false);
  loadError = $state('');
  themeMode = $state<ThemeMode>('auto');
  resolvedTheme = $state<'light' | 'dark'>('light');
  refreshMs = $state(15_000);
  alertsActive = $state(false);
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
  private assistantES: EventSource | null = null;
  private presenceTimer: ReturnType<typeof setInterval> | null = null;
  private overviewBadgeTimer: ReturnType<typeof setTimeout> | null = null;
  private overviewBadgeSeq = 0;
  private refreshSeq = 0;
  private routeCleanups: (() => void)[] = [];
  private routeAbortController: AbortController | null = null;
  lastNonFatalError = '';

  get currentSignal() {
    if (!this.routeAbortController) {
      this.routeAbortController = new AbortController();
    }

    return this.routeAbortController.signal;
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
      focusElementIfConnected(el);
    }
  }

  openModal<TProps extends Record<never, never>>(
    title: string,
    component: Component<TProps>,
    props?: TProps,
    opts: ModalOptions = {}
  ) {
    this.captureFocusedElement();
    this.modalStack = [createComponentModalDescriptor(title, component, props, opts)];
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
  }

  toggleAlerts() {
    return toggleBrowserAlertsState(
      this.alertsActive,
      (msg, kind) => this.toast(msg, kind),
      () => this.updateAlertsState()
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
        void this.refresh();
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
    if (typeof navigator !== 'undefined') {
      void syncNavigatorAppBadge(computeOverviewBadgeCount(this.overview), (msg) => {
        this.lastNonFatalError = msg;
      });
    }
  }

  private async runOverviewBadgeRefresh() {
    const seq = ++this.overviewBadgeSeq;

    try {
      const ov = await api<OverviewData>('GET', '/v1/overview');

      if (seq !== this.overviewBadgeSeq) {
        return;
      }

      this.overview = ov;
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
    this.routeAbortController?.abort();
    this.routeAbortController = new AbortController();
    this.runRouteCleanups();

    const { section, sub, deniedAdmin } = resolveRouteTransition(this.isAdmin);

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

  async refresh() {
    const seq = ++this.refreshSeq;

    try {
      const ov = await api<OverviewData>('GET', '/v1/overview');

      if (seq !== this.refreshSeq) {
        return;
      }

      this.offline = typeof navigator !== 'undefined' && !navigator.onLine;
      this.loadError = '';
      this.overview = ov;
      this.caller = ov.caller;
      this.isAdmin = Boolean(ov.caller.is_admin);
      this.updateAlertsState();
      this.syncOverviewBadgeCount();
      this.ensureAssistantSSE();
      this.applyHashRoute();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;
      this.offline =
        apiErr?.status === 503 || (typeof navigator !== 'undefined' && !navigator.onLine);
      this.loadError = readErrorMessage(err);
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
    if (!this.presenceTimer) {
      this.presenceTimer = startPresenceHeartbeat({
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
    this.assistantES = connectAssistantSSE(this.assistantES, createSseHostCallbacks(this), () => {
      this.assistantES = null;
    });
  }

  handleOnline() {
    this.offline = false;

    if (!this.overview) {
      void this.refresh();

      return;
    }

    const { section: hashSection, sub } = parseHash();
    const section = resolveRouteSection(hashSection, this.route, this.isAdmin);

    if (section !== 'chat' && !shouldSkipAutoRefresh(section, sub)) {
      void this.refresh();

      return;
    }

    this.ensureAssistantSSE();
    this.scheduleOverviewBadgeRefresh();

    if (section === 'chat') {
      window.dispatchEvent(new CustomEvent('fleet-online'));
    }
  }

  cleanupTimers() {
    clearTimerRefs(this.refreshTimer, this.presenceTimer, this.assistantES);
    this.refreshTimer = null;
    this.presenceTimer = null;
    this.assistantES = null;
  }

  init() {
    return installAppLifecycle(createLifecycleHost(this));
  }
}

export const appStore = new AppStore();

export function sendReadReceipt(input: Parameters<typeof rawSendReadReceipt>[0]) {
  return rawSendReadReceipt(input, appStore.isAdmin);
}

export function getUnreadCountProp(obj: JsonObject | null | undefined, key: string) {
  return getNumberProp(obj, key);
}
