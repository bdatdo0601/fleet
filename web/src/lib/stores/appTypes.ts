import { type Component, mount, tick, unmount } from 'svelte';
import type { ModalOptions } from '../types';

export const SSE_EVENT_TYPES = [
  'ready',
  'run.started',
  'run.updated',
  'run.delta',
  'run.tool',
  'run.round',
  'run.steered',
  'run.ended',
  'message.created',
  'message.updated',
  'messages.invalidate',
  'topics_updated',
  'approval',
  'approval_decided',
  'channel_reset',
  'channels_updated',
  'config_updated',
  'location_updated',
  'grant_updated',
  'timers_updated',
  'digest_updated',
  'briefing_updated',
  'triage_updated',
  'outbox',
  'event_routed',
  'attention_updated',
  'session_progress',
  'session_owners_updated',
  'watch_created',
  'watch_deleted',
  'inbox_updated',
] as const;

export type ThemeMode = 'auto' | 'light' | 'dark';

export type ToastKind = 'info' | 'ok' | 'warn' | 'error';

export type SseStatus = 'disconnected' | 'connecting' | 'live' | 'reconnecting';

export interface ToastItem {
  id: number;
  message: string;
  kind: ToastKind;
}

export interface ModalDescriptor {
  busy?: boolean;
  id?: number;
  title: string;
  mountBody?: (target: HTMLElement) => () => void;
  confirmMessage?: string;
  confirmLabel?: string;
  confirmDanger?: boolean;
  onConfirmResolve?: (accepted: boolean) => void;
  wide?: boolean;
  fullscreen?: boolean;
  disableEscapeClose?: boolean;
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
    id: 'overview',
    label: 'Overview',
    href: '#overview',
    adminOnly: false,
    icon: ['M3 9.5L12 3l9 6.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1V9.5z'],
  },
  {
    id: 'agent',
    label: 'Agent',
    href: '#agent',
    adminOnly: false,
    icon: [
      'M4 19.5A2.5 2.5 0 0 1 6.5 17H20',
      'M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z',
    ],
  },
  {
    id: 'fleet',
    label: 'Fleet',
    href: '#fleet',
    adminOnly: false,
    icon: [
      'M12 2a3 3 0 0 0-3 3v1H7a3 3 0 0 0-3 3v7a3 3 0 0 0 3 3h10a3 3 0 0 0 3-3V9a3 3 0 0 0-3-3h-2V5a3 3 0 0 0-3-3z',
      'M9 13h.01M15 13h.01',
    ],
  },
  {
    id: 'tools',
    label: 'Tools',
    href: '#tools',
    adminOnly: true,
    icon: [
      'M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z',
    ],
  },
  {
    id: 'plugins',
    label: 'Plugins',
    href: '#plugins',
    adminOnly: false,
    icon: ['M12 22v-5', 'M9 8V2', 'M15 8V2', 'M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8z'],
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

export interface NormalizedRoute {
  section: string;
  sub: string;
  adminOnly: boolean;
}

function isSubPrefix(sub: string, name: string) {
  return sub === name || sub.startsWith(`${name}/`);
}

function normalizeTelemetryRoute(sub: string) {
  const mapped = sub === 'health' ? 'ops' : sub === 'profiling' ? 'inference' : sub;

  return {
    section: 'overview',
    sub: mapped ? `observability/${mapped}` : 'observability',
    adminOnly: true,
  };
}

const LEGACY_INBOX_SUB_MAP = new Map<string, string>([
  ['triage', 'triage/policy'],
  ['policy', 'triage/policy'],
  ['decisions', 'triage/decisions'],
  ['rules', 'triage/rules'],
  ['digest', 'triage/digests'],
  ['digests', 'triage/digests'],
  ['queue', 'triage/digests'],
  ['notify', 'triage/digests'],
]);

function mapLegacyInboxSubToTriage(sub: string) {
  return LEGACY_INBOX_SUB_MAP.get(sub.trim().toLowerCase()) ?? 'triage';
}

function normalizeOverviewRoute(section: string, sub: string) {
  if (section === 'events') {
    return {
      section: 'overview',
      sub: sub ? `events/${sub}` : 'events',
      adminOnly: true,
    };
  }

  if (isSubPrefix(sub, 'inbox')) {
    const rest = sub.slice('inbox'.length).replace(/^\//, '');

    return {
      section: 'agent',
      sub: mapLegacyInboxSubToTriage(rest),
      adminOnly: true,
    };
  }

  return {
    section: 'overview',
    sub,
    adminOnly: isSubPrefix(sub, 'observability') || isSubPrefix(sub, 'events'),
  };
}

function normalizeAgentRoute(section: string, sub: string) {
  const mappedSub = section === 'agent' ? sub : sub ? `${section}/${sub}` : section;

  const adminOnly =
    section === 'skills' ||
    section === 'actions' ||
    (section === 'agent' &&
      (isSubPrefix(sub, 'skills') || isSubPrefix(sub, 'actions') || isSubPrefix(sub, 'triage')));

  return { section: 'agent', sub: mappedSub, adminOnly };
}

function normalizeFleetRoute(section: string, sub: string) {
  if (section === 'devices') {
    return { section: 'fleet', sub: 'devices', adminOnly: true };
  }

  const adminOnly =
    section === 'fleet' ? sub === 'devices' || sub === 'routing' : sub === 'routing';

  return { section: 'fleet', sub, adminOnly };
}

export function normalizeRoute(rawSection: string, rawSub = '') {
  const section = (rawSection || '').trim();
  const sub = (rawSub || '').trim();

  if (section === 'telemetry') {
    return normalizeTelemetryRoute(sub);
  }

  if (section === 'events' || section === 'overview') {
    return normalizeOverviewRoute(section, sub);
  }

  if (
    section === 'skills' ||
    section === 'memory' ||
    section === 'actions' ||
    section === 'agent'
  ) {
    return normalizeAgentRoute(section, sub);
  }

  if (section === 'devices' || section === 'agents' || section === 'fleet') {
    return normalizeFleetRoute(section, sub);
  }

  if (section === 'inbox') {
    return {
      section: 'agent',
      sub: mapLegacyInboxSubToTriage(sub),
      adminOnly: true,
    };
  }

  return {
    section,
    sub,
    adminOnly: section === 'chat' || section === 'system',
  };
}

export interface BeforeInstallPromptEvent extends Event {
  prompt: () => Promise<void>;
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>;
}

export function isAdminOnlyRoute(section: string, sub = '') {
  return normalizeRoute(section, sub).adminOnly;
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

export function isBeforeInstallPromptEvent(ev: Event): ev is BeforeInstallPromptEvent {
  return 'prompt' in ev && typeof ev.prompt === 'function';
}

export function hasSetAppBadge(
  nav: Navigator
): nav is Navigator & { setAppBadge: (count: number) => Promise<void> } {
  return 'setAppBadge' in nav && typeof nav.setAppBadge === 'function';
}

export function hasClearAppBadge(
  nav: Navigator
): nav is Navigator & { clearAppBadge: () => Promise<void> } {
  return 'clearAppBadge' in nav && typeof nav.clearAppBadge === 'function';
}

export function getDarkMediaQuery() {
  if (typeof window === 'undefined') {
    return null;
  }

  try {
    return window.matchMedia('(prefers-color-scheme: dark)');
  } catch {
    return null;
  }
}

export function focusElementIfConnected(el: HTMLElement | null) {
  if (el?.isConnected) {
    el.focus();
  }
}

function hasInertAncestor(el: HTMLElement | null) {
  let cur: HTMLElement | null = el;

  while (cur) {
    if (cur.hasAttribute('inert') || cur.inert) {
      return true;
    }

    cur = cur.parentElement;
  }

  return false;
}

export function focusElementAfterTick(el: HTMLElement | null) {
  if (!el) {
    return;
  }

  void tick().then(() => {
    if (el.isConnected && !hasInertAncestor(el)) {
      el.focus();
    }
  });
}

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(', ');

export function findVisibleFocusables(container: HTMLElement | null) {
  if (!container) {
    return [];
  }

  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => !(el.closest('[hidden], .hidden, [aria-hidden="true"]') || hasInertAncestor(el))
  );
}

export function trapFocusInContainer(container: HTMLElement | null, ev: KeyboardEvent) {
  if (ev.key !== 'Tab' || !container) {
    return false;
  }

  const focusables = findVisibleFocusables(container);

  if (focusables.length === 0) {
    ev.preventDefault();
    container.focus();

    return true;
  }

  const first = focusables[0];
  const last = focusables[focusables.length - 1];
  const active = document.activeElement;

  if (ev.shiftKey) {
    if (active === first || !(active instanceof HTMLElement && container.contains(active))) {
      ev.preventDefault();
      last.focus();

      return true;
    }

    return false;
  }

  if (active === last || !(active instanceof HTMLElement && container.contains(active))) {
    ev.preventDefault();
    first.focus();

    return true;
  }

  return false;
}

export function resolveSavedThemeState() {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return null;
  }

  const saved = localStorage.getItem('fleet_theme');
  const mode: ThemeMode = saved === 'light' || saved === 'dark' ? saved : 'auto';
  const sysDark = Boolean(getDarkMediaQuery()?.matches);

  const resolved: 'light' | 'dark' =
    mode === 'light' || mode === 'dark' ? mode : sysDark ? 'dark' : 'light';

  document.documentElement.setAttribute('data-theme', resolved);
  window.dispatchEvent(new CustomEvent('fleet-theme-change'));

  return { mode, resolved };
}

export function cycleSavedThemePreference() {
  if (typeof window === 'undefined') {
    return false;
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

  return true;
}

let nextModalId = 1;

export function createComponentModalDescriptor<TProps extends Record<never, never>>(
  title: string,
  component: Component<TProps>,
  props?: TProps,
  opts: ModalOptions = {}
) {
  return {
    id: nextModalId++,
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
    disableEscapeClose: Boolean(opts.disableEscapeClose),
    onClose: opts.onClose,
  } satisfies ModalDescriptor;
}

export function createConfirmModalEntry(
  title: string,
  message: string,
  confirmLabel: string,
  danger: boolean
) {
  let resolveFn: (accepted: boolean) => void = () => undefined;

  const promise = new Promise<boolean>((resolve) => {
    let settled = false;

    resolveFn = (accepted: boolean) => {
      if (!settled) {
        settled = true;
        resolve(accepted);
      }
    };
  });

  const descriptor: ModalDescriptor = {
    id: nextModalId++,
    title,
    confirmMessage: message,
    confirmLabel,
    confirmDanger: danger,
    onConfirmResolve: resolveFn,
  };

  return { descriptor, promise };
}

export function resolveRouteTransition(isAdmin: boolean) {
  const parsed = parseHash();
  const rawSection = parsed.section || (isAdmin ? 'chat' : 'overview');
  const norm = normalizeRoute(rawSection, parsed.sub);
  let section = norm.section;
  let sub = norm.sub;
  let deniedAdmin = false;

  if (norm.adminOnly && !isAdmin) {
    deniedAdmin = true;
    section = 'overview';
    sub = '';

    if (typeof window !== 'undefined') {
      window.location.hash = '#overview';
    }
  }

  return { section, sub, deniedAdmin };
}

export function isRouteTransitionNeeded(
  hadOverview: boolean,
  prevAdmin: boolean,
  curAdmin: boolean,
  curRoute: string,
  curSubRoute: string
) {
  if (!hadOverview || curAdmin !== prevAdmin) {
    return true;
  }

  const parsed = parseHash();
  const rawSection = parsed.section || (curAdmin ? 'chat' : 'overview');
  const norm = normalizeRoute(rawSection, parsed.sub);

  if (norm.adminOnly && !curAdmin) {
    return true;
  }

  return norm.section !== curRoute || norm.sub !== curSubRoute;
}

export function syncDocumentChatState(isChat: boolean) {
  if (typeof document === 'undefined') {
    return false;
  }

  document.documentElement.classList.toggle('view-chat', isChat);

  if (!isChat) {
    document.documentElement.classList.remove('kb-open');
    document.documentElement.style.removeProperty('--vvh');
    document.documentElement.style.removeProperty('--vvt');
  }

  return true;
}

export function canRunAutoRefresh(
  hasOverview: boolean,
  modalOpen: boolean,
  editing: boolean,
  skipSection: boolean
) {
  if (!hasOverview || typeof document === 'undefined') {
    return false;
  }

  const ae = document.activeElement;

  const typing = Boolean(ae?.closest('#app-main') && /^(INPUT|TEXTAREA|SELECT)$/.test(ae.tagName));

  return !(document.hidden || modalOpen || editing || typing || skipSection || !navigator.onLine);
}

export function applyModalConfirmResolution(stack: ModalDescriptor[], accepted: boolean) {
  const top = stack.length > 0 ? stack[stack.length - 1] : null;

  if (!top?.confirmMessage) {
    return stack;
  }

  const nextStack = stack.slice(0, -1);
  top.onConfirmResolve?.(accepted);
  top.onClose?.();

  return nextStack;
}
