import { type Component, mount, unmount } from 'svelte';
import {
  ApiError,
  api,
  copyToClipboard,
  initUserActivityTracking,
  isUserActivelyViewing,
  sendReadReceipt as rawSendReadReceipt,
  resolveRouteSection,
  shouldSkipAutoRefresh,
  syncWebPresence,
} from '../api';
import {
  getNumberProp,
  getObjectProp,
  getStringProp,
  isNumber,
  type JsonObject,
  parseJsonObject,
  readErrorMessage,
  readString,
} from '../decode';
import type { CallerInfo, ModalOptions, OverviewData } from '../types';

export const SSE_EVENT_TYPES = [
  'ready',
  'run_start',
  'run_cancelled',
  'tool_start',
  'tool_done',
  'reasoning_delta',
  'turn_round',
  'delta',
  'message',
  'message_created',
  'message_updated',
  'messages_updated',
  'message_done',
  'topics_updated',
  'approval',
  'approval_decided',
  'code_approval_wait',
  'channel_reset',
  'channels_updated',
  'config_updated',
  'location_updated',
  'grant_updated',
  'timers_updated',
  'notify_jobs_updated',
  'digest_updated',
  'outbox',
  'event_routed',
  'attention_updated',
  'session_progress',
  'watch_created',
  'run_silent',
  'error',
] as const;

export type ThemeMode = 'auto' | 'light' | 'dark';

export type ToastKind = 'info' | 'ok' | 'warn' | 'error';

export interface ToastItem {
  id: number;
  message: string;
  kind: ToastKind;
}

export interface ModalDescriptor {
  title: string;
  mountBody?: (target: HTMLElement) => () => void;
  confirmMessage?: string;
  confirmLabel?: string;
  confirmDanger?: boolean;
  onConfirmResolve?: (accepted: boolean) => void;
  wide?: boolean;
  fullscreen?: boolean;
  onClose?: () => void;
}

export interface NavItem {
  id: string;
  label: string;
  href: string;
  adminOnly: boolean;
  icon: string[];
}

export const NAV_ITEMS: NavItem[] = [
  {
    id: 'chat',
    label: 'Chat',
    href: '#chat',
    adminOnly: true,
    icon: ['M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z'],
  },
  {
    id: 'inbox',
    label: 'Inbox',
    href: '#inbox',
    adminOnly: true,
    icon: [
      'M22 12h-6l-2 3h-4l-2-3H2',
      'M5.45 5.11L2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z',
    ],
  },
  {
    id: 'overview',
    label: 'Overview',
    href: '#overview',
    adminOnly: false,
    icon: ['M3 9.5L12 3l9 6.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1V9.5z'],
  },
  {
    id: 'skills',
    label: 'Skills',
    href: '#skills',
    adminOnly: true,
    icon: [
      'M4 19.5A2.5 2.5 0 0 1 6.5 17H20',
      'M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z',
    ],
  },
  {
    id: 'agents',
    label: 'Agents',
    href: '#agents',
    adminOnly: false,
    icon: [
      'M12 2a3 3 0 0 0-3 3v1H7a3 3 0 0 0-3 3v7a3 3 0 0 0 3 3h10a3 3 0 0 0 3-3V9a3 3 0 0 0-3-3h-2V5a3 3 0 0 0-3-3z',
      'M9 13h.01M15 13h.01',
    ],
  },
  {
    id: 'memory',
    label: 'Memory',
    href: '#memory',
    adminOnly: false,
    icon: [
      'M4 6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6z',
      'M8 9h8M8 13h6M8 17h4',
    ],
  },
  {
    id: 'devices',
    label: 'Devices',
    href: '#devices',
    adminOnly: true,
    icon: ['M4 5h16v10H4z', 'M8 19h8M12 15v4'],
  },
  {
    id: 'slacker',
    label: 'Slacker',
    href: '#slacker',
    adminOnly: true,
    icon: ['M4 9h16M4 15h16M9 4v16M15 4v16'],
  },
  {
    id: 'system',
    label: 'System',
    href: '#system',
    adminOnly: true,
    icon: [
      'M12 3v3M12 18v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M3 12h3M18 12h3M4.9 19.1L7 17M17 7l2.1-2.1',
      'M12 8.5a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z',
    ],
  },
];

interface BeforeInstallPromptEvent extends Event {
  prompt: () => Promise<void>;
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>;
}

export function parseHash() {
  if (typeof window === 'undefined') {
    return { section: '', sub: '' };
  }

  const raw = (window.location.hash || '').replace(/^#/, '');

  if (!raw) {
    return { section: '', sub: '' };
  }

  const slashIdx = raw.indexOf('/');

  if (slashIdx < 0) {
    return { section: raw, sub: '' };
  }

  return { section: raw.slice(0, slashIdx), sub: raw.slice(slashIdx + 1) };
}

function isBeforeInstallPromptEvent(ev: Event): ev is BeforeInstallPromptEvent {
  return 'prompt' in ev && typeof ev.prompt === 'function';
}

function hasSetAppBadge(
  nav: Navigator
): nav is Navigator & { setAppBadge: (count: number) => Promise<void> } {
  return 'setAppBadge' in nav && typeof nav.setAppBadge === 'function';
}

function hasClearAppBadge(
  nav: Navigator
): nav is Navigator & { clearAppBadge: () => Promise<void> } {
  return 'clearAppBadge' in nav && typeof nav.clearAppBadge === 'function';
}

function getDarkMediaQuery() {
  if (typeof window === 'undefined') {
    return null;
  }

  try {
    return window.matchMedia('(prefers-color-scheme: dark)');
  } catch {
    return null;
  }
}

function focusElementIfConnected(el: HTMLElement | null) {
  if (el?.isConnected) {
    el.focus();
  }
}

class AppStore {
  overview = $state<OverviewData | null>(null);
  caller = $state<CallerInfo | null>(null);
  isAdmin = $state(false);
  route = $state('overview');
  subRoute = $state('');
  routeEpoch = $state(0);
  activeChatChannel = $state('');
  activeChatTopic = $state('');
  sseStatus = $state<'disconnected' | 'connecting' | 'live' | 'reconnecting'>('disconnected');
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
      const oldest = this.toasts[0];
      this.dismissToast(oldest.id);
    }

    const id = this.nextToastID++;
    this.toasts = [...this.toasts, { id, message: text, kind }];
    const timer = setTimeout(() => this.dismissToast(id), kind === 'error' ? 5000 : 4000);
    this.toastTimers.set(id, timer);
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

    if (ok) {
      this.toast('Copied to clipboard', 'ok');
    } else {
      this.toast('Copy failed — select and copy manually', 'warn');
    }

    return ok;
  }

  openModal<TProps extends Record<never, never>>(
    title: string,
    component: Component<TProps>,
    props?: TProps,
    opts: ModalOptions = {}
  ) {
    if (
      !this.modalOpen &&
      typeof document !== 'undefined' &&
      document.activeElement instanceof HTMLElement
    ) {
      this.lastFocusedEl = document.activeElement;
    }

    const desc: ModalDescriptor = {
      title,
      mountBody: (target: HTMLElement) => {
        const instance = mount(component, {
          target,
          // WARNING: TProps matches component's own props parameter from openModal call site.
          props: (props ?? {}) as TProps,
        });

        return () => {
          void unmount(instance);
        };
      },
      wide: Boolean(opts.wide),
      fullscreen: Boolean(opts.fullscreen),
      onClose: opts.onClose,
    };

    this.modalStack = [desc];
  }

  closeModal(runOnClose = true) {
    if (this.modalStack.length === 0) {
      return;
    }

    const top = this.modalStack[this.modalStack.length - 1];
    this.modalStack = this.modalStack.slice(0, -1);

    if (top.confirmMessage && top.onConfirmResolve) {
      top.onConfirmResolve(false);
    }

    if (runOnClose && top.onClose) {
      top.onClose();
    }

    if (this.modalStack.length === 0) {
      const el = this.lastFocusedEl;
      this.lastFocusedEl = null;
      focusElementIfConnected(el);
    }
  }

  confirmDialog(title: string, message: string, confirmLabel = 'Confirm', danger = false) {
    if (
      !this.modalOpen &&
      typeof document !== 'undefined' &&
      document.activeElement instanceof HTMLElement
    ) {
      this.lastFocusedEl = document.activeElement;
    }

    return new Promise<boolean>((resolve) => {
      let settled = false;

      const settle = (accepted: boolean) => {
        if (settled) {
          return;
        }

        settled = true;
        resolve(accepted);
      };

      this.modalStack = [
        ...this.modalStack,
        {
          title,
          confirmMessage: message,
          confirmLabel,
          confirmDanger: danger,
          onConfirmResolve: settle,
        },
      ];
    });
  }

  resolveConfirm(accepted: boolean) {
    const top = this.activeModal;

    if (!top?.confirmMessage) {
      return;
    }

    const resolve = top.onConfirmResolve;

    if (accepted) {
      const prevStack = this.modalStack.slice(0, -1);
      this.modalStack = [];
      resolve?.(true);

      for (const m of prevStack.reverse()) {
        m.onClose?.();
      }

      const el = this.lastFocusedEl;
      this.lastFocusedEl = null;
      focusElementIfConnected(el);
    } else {
      this.modalStack = this.modalStack.slice(0, -1);
      resolve?.(false);

      if (this.modalStack.length === 0) {
        const el = this.lastFocusedEl;
        this.lastFocusedEl = null;
        focusElementIfConnected(el);
      }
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
    if (typeof window === 'undefined' || typeof document === 'undefined') {
      return;
    }

    const saved = localStorage.getItem('fleet_theme');
    const mode: ThemeMode = saved === 'light' || saved === 'dark' ? saved : 'auto';
    const sysDark = Boolean(getDarkMediaQuery()?.matches);

    const resolved: 'light' | 'dark' =
      mode === 'light' || mode === 'dark' ? mode : sysDark ? 'dark' : 'light';

    this.themeMode = mode;
    this.resolvedTheme = resolved;
    document.documentElement.setAttribute('data-theme', resolved);
    window.dispatchEvent(new CustomEvent('fleet-theme-change'));
  }

  toggleTheme() {
    if (typeof window === 'undefined') {
      return;
    }

    const saved = localStorage.getItem('fleet_theme');
    let next: ThemeMode;

    if (saved === 'dark') {
      next = 'light';
    } else if (saved === 'light') {
      next = 'auto';
    } else {
      const sysDark = Boolean(getDarkMediaQuery()?.matches);
      next = sysDark ? 'light' : 'dark';
    }

    if (next === 'auto') {
      localStorage.removeItem('fleet_theme');
    } else {
      localStorage.setItem('fleet_theme', next);
    }

    this.applySavedTheme();
  }

  updateAlertsState() {
    if (typeof window === 'undefined') {
      this.alertsActive = false;

      return;
    }

    this.alertsActive =
      localStorage.getItem('fleet_alerts') === '1' &&
      typeof Notification !== 'undefined' &&
      Notification.permission === 'granted';
  }

  async toggleAlerts() {
    if (
      typeof window === 'undefined' ||
      !window.isSecureContext ||
      typeof Notification === 'undefined'
    ) {
      this.toast('Browser notifications require HTTPS (configure `fleet tls`)', 'warn');

      return;
    }

    if (this.alertsActive) {
      localStorage.setItem('fleet_alerts', '0');
      this.updateAlertsState();
      this.toast('Desktop PWA alerts muted', 'info');

      return;
    }

    let perm = Notification.permission;

    if (perm === 'default') {
      perm = await Notification.requestPermission();
    }

    if (perm !== 'granted') {
      this.toast('Notification permission was denied by browser', 'warn');
      this.updateAlertsState();

      return;
    }

    localStorage.setItem('fleet_alerts', '1');
    this.updateAlertsState();
    this.toast('Desktop PWA alerts enabled', 'ok');
  }

  async promptInstall() {
    if (!this.installPrompt) {
      return;
    }

    await this.installPrompt.prompt();

    try {
      await this.installPrompt.userChoice;
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }

    this.installPrompt = null;
  }

  setAutoRefresh(ms: number) {
    this.refreshMs = ms;

    if (typeof localStorage !== 'undefined') {
      localStorage.setItem('fleet_refresh_ms', String(ms));
    }

    if (this.refreshTimer) {
      clearInterval(this.refreshTimer);
      this.refreshTimer = null;
    }

    if (ms > 0 && typeof window !== 'undefined') {
      this.refreshTimer = setInterval(() => {
        if (!this.overview) {
          return;
        }

        const { section: hashSection, sub } = parseHash();
        const section = resolveRouteSection(hashSection, this.route, this.isAdmin);
        const skipSection = shouldSkipAutoRefresh(section, sub);
        const ae = document.activeElement;

        const typing = Boolean(
          ae?.closest('#app-main') && /^(INPUT|TEXTAREA|SELECT)$/.test(ae.tagName)
        );

        if (
          document.hidden ||
          this.modalOpen ||
          this.editing ||
          typing ||
          skipSection ||
          !navigator.onLine
        ) {
          return;
        }

        void this.refresh();
      }, ms);
    }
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
    if (!ov?.assistant) {
      return 0;
    }

    return (ov.assistant.pending_approvals || 0) + (ov.assistant.needs_user_topics || 0);
  }

  private async syncNavigatorAppBadge(count: number) {
    try {
      if (count > 0 && hasSetAppBadge(navigator)) {
        await navigator.setAppBadge(count);
      } else if (count <= 0 && hasClearAppBadge(navigator)) {
        await navigator.clearAppBadge();
      }
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }
  }

  syncOverviewBadgeCount() {
    const waitingCount = this.overview?.agents?.waiting || 0;
    const attentionCount = this.overview?.assistant?.attention_count || 0;
    const count = Math.max(this.chatBadgeCount(this.overview) + waitingCount, attentionCount);

    if (typeof navigator === 'undefined') {
      return;
    }

    void this.syncNavigatorAppBadge(count);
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

    if (this.routeAbortController) {
      this.routeAbortController.abort();
    }

    this.routeAbortController = new AbortController();
    this.runRouteCleanups();

    let { section, sub } = parseHash();

    if (!section) {
      section = this.isAdmin ? 'chat' : 'overview';
    }

    if (
      (section === 'devices' ||
        section === 'system' ||
        section === 'slacker' ||
        section === 'chat' ||
        section === 'inbox' ||
        section === 'skills') &&
      !this.isAdmin
    ) {
      this.toast('Admin device required for that view', 'warn');
      section = 'overview';
      sub = '';

      if (typeof window !== 'undefined') {
        window.location.hash = '#overview';
      }
    }

    this.route = section;
    this.subRoute = sub;
    this.editing = false;
    this.routeEpoch += 1;

    const isChat = section === 'chat';

    if (typeof document !== 'undefined') {
      document.documentElement.classList.toggle('view-chat', isChat);

      if (!isChat) {
        this.activeChatChannel = '';
        this.activeChatTopic = '';
        document.documentElement.classList.remove('kb-open');
        document.documentElement.style.removeProperty('--vvh');
        document.documentElement.style.removeProperty('--vvt');
      }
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

  private showBrowserAlert(title: string, body: string, channelID: string) {
    if (typeof document === 'undefined' || !document.hidden || !this.alertsActive) {
      return;
    }

    try {
      const n = new Notification(title || 'Fleet Assistant', {
        body: body || '',
        tag: `fleet-${channelID || 'general'}`,
      });

      n.onclick = () => {
        try {
          window.focus();
        } catch (err) {
          this.lastNonFatalError = readErrorMessage(err);
        }

        this.navigate(`#chat/${channelID || 'general'}`);
        n.close();
      };
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }
  }

  private async postWebPresence(visible: boolean) {
    const active = visible && isUserActivelyViewing();

    try {
      await fetch('/v1/assistant/presence', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          visible,
          active,
          route: this.route || '',
          channel_id: this.activeChatChannel || '',
          topic_id: this.activeChatTopic || '',
        }),
        keepalive: true,
      });
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }
  }

  private reportWebPresence(visible: boolean) {
    if (!this.isAdmin || typeof fetch === 'undefined') {
      return;
    }

    void this.postWebPresence(visible);
  }

  private startPresenceHeartbeat() {
    if (this.presenceTimer || typeof window === 'undefined') {
      return;
    }

    initUserActivityTracking(() => {
      if (this.sseStatus === 'live') {
        this.reportWebPresence(!document.hidden);
      }
    });
    window.addEventListener('fleet-presence-sync', () => {
      if (this.sseStatus === 'live') {
        this.reportWebPresence(!document.hidden);
      }
    });
    document.addEventListener('visibilitychange', () => {
      if (this.sseStatus === 'live') {
        this.reportWebPresence(!document.hidden);
      }
    });
    window.addEventListener('pagehide', () => this.reportWebPresence(false));
    this.presenceTimer = setInterval(() => {
      if (!document.hidden && this.sseStatus === 'live') {
        this.reportWebPresence(true);
      }
    }, 45_000);
  }

  dispatchSSE(type: string, payload: JsonObject) {
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('fleet-sse', { detail: { type, payload } }));
    }
  }

  private handleOutboxSSE(payload: JsonObject) {
    const it = getObjectProp(payload, 'data') ?? {};
    const ch = getStringProp(payload, 'channel_id') || getStringProp(it, 'channel_id') || 'general';

    if (ch === 'events') {
      return;
    }

    const title = getStringProp(it, 'title') || `Assistant (#${ch})`;
    const body = getStringProp(it, 'body');

    if (!document.hidden) {
      this.toast(`${title}: ${body}`, getStringProp(it, 'priority') === 'urgent' ? 'warn' : 'info');

      const idVal = it.id;

      if (isUserActivelyViewing() && isNumber(idVal)) {
        void rawSendReadReceipt({ channelID: ch, outboxIDs: [idVal] }, this.isAdmin);
      }
    } else {
      this.showBrowserAlert(title, body, ch);
    }
  }

  private notifyApprovalNeeded(ch: string, toolName: string, summary: string) {
    const viewingChannel = this.route === 'chat' && this.activeChatChannel === ch;

    if (toolName === 'frontier_escalation') {
      if (!(document.hidden || viewingChannel)) {
        this.toast(`Frontier check (#${ch}): ${summary || 'Approve model escalation?'}`, 'info');
      }

      return;
    }

    if (document.hidden) {
      this.showBrowserAlert(`Approval needed (#${ch})`, summary || toolName, ch);

      return;
    }

    if (!viewingChannel) {
      this.toast(`Approval needed (#${ch}): ${summary || toolName || 'tool'}`, 'warn');
    }
  }

  private handleApprovalSSE(payload: JsonObject) {
    const apr = getObjectProp(payload, 'data') ?? {};

    const ch =
      getStringProp(payload, 'channel_id') || getStringProp(apr, 'channel_id') || 'general';

    if (ch !== 'events') {
      if (this.overview?.assistant) {
        this.overview.assistant.pending_approvals =
          (this.overview.assistant.pending_approvals || 0) + 1;
      }

      this.syncOverviewBadgeCount();
    }

    this.scheduleOverviewBadgeRefresh();

    if (ch === 'events') {
      return;
    }

    this.notifyApprovalNeeded(ch, getStringProp(apr, 'tool_name'), getStringProp(apr, 'summary'));
  }

  private handleApprovalDecidedSSE(payload: JsonObject) {
    const apr = getObjectProp(payload, 'data') ?? {};
    const ch = getStringProp(payload, 'channel_id') || getStringProp(apr, 'channel_id');

    if (ch !== 'events') {
      if (this.overview?.assistant) {
        this.overview.assistant.pending_approvals = Math.max(
          0,
          (this.overview.assistant.pending_approvals || 0) - 1
        );
      }

      this.syncOverviewBadgeCount();
    }

    this.scheduleOverviewBadgeRefresh();
  }

  private handleSSEFrame(evType: string, payload: JsonObject) {
    if (evType === 'ready') {
      this.sseStatus = 'live';
      this.dispatchSSE('status', { status: 'live' });
      this.startPresenceHeartbeat();
      this.reportWebPresence(!document.hidden);
      this.scheduleOverviewBadgeRefresh();
    } else if (evType === 'outbox') {
      this.handleOutboxSSE(payload);
    } else if (evType === 'approval') {
      this.handleApprovalSSE(payload);
    } else if (evType === 'approval_decided') {
      this.handleApprovalDecidedSSE(payload);
    } else if (
      evType === 'topics_updated' ||
      evType === 'attention_updated' ||
      evType === 'digest_updated' ||
      evType === 'channel_reset' ||
      evType === 'timers_updated' ||
      evType === 'notify_jobs_updated'
    ) {
      this.scheduleOverviewBadgeRefresh();
    }

    this.dispatchSSE(evType, payload);
  }

  ensureAssistantSSE() {
    if (typeof EventSource === 'undefined') {
      return;
    }

    if (!this.isAdmin) {
      if (this.assistantES) {
        this.assistantES.close();
        this.assistantES = null;
      }

      this.sseStatus = 'disconnected';

      return;
    }

    if (this.assistantES) {
      if (this.assistantES.readyState !== EventSource.CLOSED) {
        return;
      }

      this.assistantES.close();
      this.assistantES = null;
    }

    this.sseStatus = 'connecting';
    this.assistantES = new EventSource('/v1/assistant/stream');
    this.assistantES.onerror = () => {
      if (this.assistantES && this.assistantES.readyState === EventSource.CLOSED) {
        this.assistantES.close();
        this.assistantES = null;
        this.sseStatus = 'disconnected';
        this.dispatchSSE('status', { status: 'disconnected' });

        return;
      }

      this.sseStatus = 'reconnecting';
      this.dispatchSSE('status', { status: 'reconnecting' });
    };

    for (const evType of SSE_EVENT_TYPES) {
      this.assistantES.addEventListener(evType, (ev: Event) => {
        let payload: JsonObject = {};

        if (ev instanceof MessageEvent) {
          const rawData = readString(ev.data);

          if (rawData) {
            try {
              payload = parseJsonObject(rawData) ?? {};
            } catch {
              payload = {};
            }
          }
        }

        this.handleSSEFrame(evType, payload);
      });
    }
  }

  private async registerServiceWorker() {
    try {
      await navigator.serviceWorker.register('/sw.js');
    } catch (err) {
      this.lastNonFatalError = readErrorMessage(err);
    }
  }

  private handleOnline() {
    this.offline = false;

    if (!this.overview) {
      void this.refresh();

      return;
    }

    const { section: hashSection, sub } = parseHash();
    const section = resolveRouteSection(hashSection, this.route, this.isAdmin);

    if (section === 'chat') {
      this.ensureAssistantSSE();
      this.scheduleOverviewBadgeRefresh();
      window.dispatchEvent(new CustomEvent('fleet-online'));

      return;
    }

    if (shouldSkipAutoRefresh(section, sub)) {
      this.ensureAssistantSSE();
      this.scheduleOverviewBadgeRefresh();

      return;
    }

    void this.refresh();
  }

  init() {
    if (typeof window === 'undefined') {
      return () => undefined;
    }

    this.applySavedTheme();
    this.updateAlertsState();
    this.offline = typeof navigator !== 'undefined' && !navigator.onLine;

    const darkMedia = getDarkMediaQuery();

    const onDarkChange = () => {
      const saved = localStorage.getItem('fleet_theme');

      if (saved !== 'light' && saved !== 'dark') {
        this.applySavedTheme();
      }
    };

    darkMedia?.addEventListener('change', onDarkChange);

    if ('serviceWorker' in navigator && window.isSecureContext) {
      void this.registerServiceWorker();
    }

    const onBeforeInstall = (ev: Event) => {
      ev.preventDefault();

      if (isBeforeInstallPromptEvent(ev)) {
        this.installPrompt = ev;
      }
    };

    const onAppInstalled = () => {
      this.installPrompt = null;
      this.toast('Fleet installed as app', 'ok');
    };

    window.addEventListener('beforeinstallprompt', onBeforeInstall);
    window.addEventListener('appinstalled', onAppInstalled);

    const savedRefresh = Number.parseInt(localStorage.getItem('fleet_refresh_ms') || '15000', 10);
    this.setAutoRefresh(Number.isNaN(savedRefresh) ? 15_000 : savedRefresh);

    const onOnline = () => this.handleOnline();

    const onOffline = () => {
      this.offline = true;
    };

    const onOverviewRefresh = () => {
      this.scheduleOverviewBadgeRefresh();
    };

    const onHashChange = () => {
      if (!this.overview) {
        void this.refresh();
      } else {
        this.applyHashRoute();
      }
    };

    window.addEventListener('online', onOnline);
    window.addEventListener('offline', onOffline);
    window.addEventListener('fleet-overview-refresh', onOverviewRefresh);
    window.addEventListener('hashchange', onHashChange);

    void this.refresh();

    return () => {
      darkMedia?.removeEventListener('change', onDarkChange);
      window.removeEventListener('beforeinstallprompt', onBeforeInstall);
      window.removeEventListener('appinstalled', onAppInstalled);
      window.removeEventListener('online', onOnline);
      window.removeEventListener('offline', onOffline);
      window.removeEventListener('fleet-overview-refresh', onOverviewRefresh);
      window.removeEventListener('hashchange', onHashChange);

      if (this.refreshTimer) {
        clearInterval(this.refreshTimer);
        this.refreshTimer = null;
      }

      if (this.presenceTimer) {
        clearInterval(this.presenceTimer);
        this.presenceTimer = null;
      }

      if (this.assistantES) {
        this.assistantES.close();
        this.assistantES = null;
      }
    };
  }
}

export const appStore = new AppStore();

export function sendReadReceipt(input: Parameters<typeof rawSendReadReceipt>[0]) {
  return rawSendReadReceipt(input, appStore.isAdmin);
}

export function getUnreadCountProp(obj: JsonObject | null | undefined, key: string) {
  return getNumberProp(obj, key);
}
