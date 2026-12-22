import { sessionCaps } from '../agents';
import { appStore } from '../stores/app.svelte';
import type { AgentSession } from '../types';

export interface NavigatorLike {
  userAgent?: string;
  platform?: string;
  maxTouchPoints?: number;
}

export type ClientPlatform = 'android' | 'ios' | 'macos' | 'other';

export interface RexTargetInfo {
  host: string;
  device: string;
  session: string;
  block: string;
  rexPocketUrl: string;
  rexAppUrl: string;
}

export interface ResolvedSessionDeepLink {
  kind: 'web' | 'terminal';
  platform: string;
  label: string;
  appUrl: string;
  appLabel: string;
  url: string;
  copyText: string;
  hint: string;
  rexTarget: RexTargetInfo | null;
}

export interface RexPocketHrefParams {
  host?: string;
  device?: string;
  session?: string;
  block?: string;
}

export type DeepLinkSession = Partial<AgentSession> & {
  full_raw_id?: string;
  remote_url?: string;
  rex_session?: string;
  rex_block?: string;
};

function trimStr(val: string | undefined) {
  return (val || '').trim();
}

function defaultNavigator() {
  try {
    return typeof navigator !== 'undefined' ? navigator : null;
  } catch {
    return null;
  }
}

/**
 * Detect client OS platform for provider deep links (handles iPadOS desktop-mode UA).
 */
export function detectClientPlatform(nav: NavigatorLike | null = defaultNavigator()) {
  if (!nav) {
    return 'other' satisfies ClientPlatform;
  }

  const ua = nav.userAgent || '';
  const plat = nav.platform || '';
  const maxTouch = nav.maxTouchPoints ?? 0;

  if (/Android/i.test(ua)) {
    return 'android' satisfies ClientPlatform;
  }

  if (
    /iPad|iPhone|iPod/i.test(ua) ||
    ((/Macintosh|MacIntel/i.test(ua) || /MacIntel/i.test(plat)) && maxTouch > 1)
  ) {
    return 'ios' satisfies ClientPlatform;
  }

  if (/Macintosh|Mac OS X|MacIntel/i.test(ua) || /Mac/i.test(plat)) {
    return 'macos' satisfies ClientPlatform;
  }

  return 'other' satisfies ClientPlatform;
}

function hasControlChars(s: string) {
  for (let i = 0; i < s.length; i += 1) {
    const code = s.charCodeAt(i);

    if (code < 32 || code === 127) {
      return true;
    }
  }

  return false;
}

/**
 * Validate external deep-link URLs (https://, ssh://, rexpocket://open, and rex://).
 */
export function sanitizeExternalHref(raw: string | null | undefined) {
  const trimmed = (raw || '').trim();

  if (!trimmed || hasControlChars(trimmed)) {
    return '';
  }

  try {
    const u = new URL(trimmed);
    const proto = u.protocol.toLowerCase();

    if (proto === 'https:' || proto === 'ssh:') {
      return u.hostname ? u.toString() : '';
    }

    if (proto === 'rexpocket:') {
      return u.hostname.toLowerCase() === 'open' ? u.toString() : '';
    }

    if (proto === 'rex:') {
      return u.toString();
    }

    return '';
  } catch {
    return '';
  }
}

/**
 * Build a sanitized rexpocket://open deep-link URL targeting a host/session/block.
 */
export function buildRexPocketHref({
  host = '',
  device = '',
  session = '',
  block = '',
}: RexPocketHrefParams = {}) {
  const h = host.trim();
  const d = device.trim();
  const s = session.trim();
  const b = block.trim();
  const targetHost = h || d;

  if (!targetHost) {
    return '';
  }

  const params = new URLSearchParams();
  params.set('host', targetHost);

  if (d && d !== targetHost) {
    params.set('device', d);
  }

  if (s) {
    params.set('session', s);
  }

  if (b) {
    params.set('block', b);
  }

  return sanitizeExternalHref(`rexpocket://open?${params.toString()}`);
}

function buildSSHAttachCommand(session: DeepLinkSession, deviceHost: string) {
  const dev = (session.device || '').trim();
  const host = (deviceHost || dev || 'host').trim();
  const rawHarness = (session.harness || 'claude').trim().toLowerCase();
  const cliHarness = rawHarness === 'antigravity' ? 'agy' : rawHarness;
  const target = (session.name || session.session_id || '').trim();

  if (!target) {
    return `ssh ${host}`;
  }

  return `ssh ${host} -t 'fleet session ${cliHarness} attach ${target}'`;
}

interface RexAppLink {
  appUrl: string;
  appLabel: string;
  appName: string;
}

function buildRexAppLink(platform: string, rexPocketUrl: string, rexAppUrl: string) {
  if (platform === 'android') {
    return {
      appUrl: rexPocketUrl,
      appLabel: rexPocketUrl ? 'RexPocket ↗' : '',
      appName: 'RexPocket',
    } satisfies RexAppLink;
  }

  if (platform === 'ios' || platform === 'macos') {
    return { appUrl: rexAppUrl, appLabel: 'Rex ↗', appName: 'Rex' } satisfies RexAppLink;
  }

  return {
    appUrl: rexPocketUrl,
    appLabel: rexPocketUrl ? 'RexPocket ↗' : '',
    appName: 'Rex / RexPocket',
  } satisfies RexAppLink;
}

function resolveRexTerminalHint(platform: string) {
  if (platform === 'android') {
    return 'Opens host & session in RexPocket (requires rexpocket:// intent filter) or copy SSH attach.';
  }

  if (platform === 'ios') {
    return 'Opens the official Rex app on iPad/iOS (no session URL path yet; select host & session below).';
  }

  if (platform === 'macos') {
    return 'Opens the official Rex app on macOS, or copy the SSH attach command.';
  }

  return 'Open in Rex / RexPocket or copy SSH attach command.';
}

function resolveRexTerminalLabel(platform: string) {
  if (platform === 'android') {
    return 'RexPocket';
  }

  if (platform === 'ios') {
    return 'Rex';
  }

  return 'Rex / SSH';
}

interface DeepLinkContext {
  s: DeepLinkSession;
  platform: string;
  remoteURL: string;
  sshHref: string;
  sshAttachCmd: string;
  rexTarget: RexTargetInfo | null;
  appUrl: string;
  appLabel: string;
}

function buildRexTargetInfo(s: DeepLinkSession, remoteUI: string, device: string, rexHost: string) {
  const backend = trimStr(s.backend).toLowerCase();
  const rexSession = trimStr(s.rex_session);
  const rexBlock = trimStr(s.rex_block);

  const hasRexMetadata =
    remoteUI === 'rex_terminal' ||
    (backend === 'rex' && Boolean(rexHost || rexSession || rexBlock));

  if (!hasRexMetadata) {
    return null;
  }

  const rexPocketUrl = buildRexPocketHref({
    host: rexHost,
    device,
    session: rexSession,
    block: rexBlock,
  });

  const rexAppUrl = sanitizeExternalHref('rex://');

  return {
    host: rexHost,
    device,
    session: rexSession,
    block: rexBlock,
    rexPocketUrl,
    rexAppUrl,
  } satisfies RexTargetInfo;
}

function normalizeAntigravityRemoteUrl(raw: string) {
  const clean = sanitizeExternalHref(raw);

  if (!clean) {
    return '';
  }

  try {
    const u = new URL(clean);

    if (
      u.protocol.toLowerCase() === 'https:' &&
      u.hostname.toLowerCase() === 'antigravity.google' &&
      (u.pathname.startsWith('/r/') || u.pathname.startsWith('/remote/'))
    ) {
      u.hostname = 'antigravity.google.com';

      return u.toString();
    }

    return clean;
  } catch {
    return clean;
  }
}

function resolveEffectiveRemoteUI(s: DeepLinkSession, remoteUI: string, remoteURL: string) {
  const harness = trimStr(s.harness).toLowerCase();
  const backend = trimStr(s.backend).toLowerCase();

  if (harness === 'antigravity' || harness === 'agy') {
    if (remoteUI === 'antigravity_app_web') {
      return 'antigravity_app_web';
    }

    if (
      remoteUI === 'antigravity_remote_control' ||
      remoteUI === 'rex_terminal' ||
      remoteUI === 'none' ||
      remoteURL !== ''
    ) {
      return backend === 'app' ? 'antigravity_app_web' : 'antigravity_remote_control';
    }
  }

  return remoteUI;
}

function buildDeepLinkContext(
  session: DeepLinkSession | null | undefined,
  deviceIPMap: Readonly<Record<string, string | undefined>>,
  opts: { platform?: string }
) {
  const s = session || {};
  const caps = sessionCaps(s);
  const remoteURL = normalizeAntigravityRemoteUrl(s.remote_url || '');

  const remoteUI = resolveEffectiveRemoteUI(
    s,
    trimStr(caps.remote_ui || 'none').toLowerCase(),
    remoteURL
  );

  const platform = trimStr(opts.platform || detectClientPlatform()).toLowerCase();
  const device = trimStr(s.device);
  const deviceIP = trimStr(deviceIPMap[device]);
  const sshHref = deviceIP ? sanitizeExternalHref(`ssh://${deviceIP}`) : '';
  const sshAttachCmd = buildSSHAttachCommand(s, deviceIP || device);
  const rexTarget = buildRexTargetInfo(s, remoteUI, device, deviceIP || device);

  const rexAppLink = rexTarget
    ? buildRexAppLink(platform, rexTarget.rexPocketUrl, rexTarget.rexAppUrl)
    : { appUrl: '', appLabel: '' };

  return {
    remoteUI,
    ctx: {
      s,
      platform,
      remoteURL,
      sshHref,
      sshAttachCmd,
      rexTarget,
      appUrl: rexAppLink.appUrl,
      appLabel: rexAppLink.appLabel,
    } satisfies DeepLinkContext,
  };
}

/**
 * Resolve provider-specific Open-in-App deep link and fallback attach metadata.
 */
export function resolveSessionDeepLink(
  session: DeepLinkSession | null | undefined,
  deviceIPMap: Readonly<Record<string, string | undefined>> = {},
  opts: { platform?: string } = {}
) {
  const { remoteUI, ctx } = buildDeepLinkContext(session, deviceIPMap, opts);

  switch (remoteUI) {
    case 'antigravity_app_web':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: 'Antigravity ↗',
        appUrl: '',
        appLabel: '',
        url: ctx.remoteURL || 'https://antigravity.google.com',
        copyText: (ctx.s.full_raw_id || ctx.s.title || ctx.s.name || ctx.s.session_id || '').trim(),
        hint: ctx.remoteURL
          ? 'Opens this session in the Antigravity app (iOS/Android) or web.'
          : 'Opens Antigravity dashboard (conversation ID copied on fallback).',
        rexTarget: null,
      } satisfies ResolvedSessionDeepLink;
    case 'antigravity_remote_control':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: 'Antigravity ↗',
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.remoteURL || 'https://antigravity.google.com',
        copyText: ctx.sshAttachCmd,
        hint: ctx.remoteURL
          ? 'Opens this session in the Antigravity app (iOS/Android) or web; Rex/SSH available in Details.'
          : 'Opens Antigravity dashboard (direct session link pending Remote Control capture; Rex/SSH available in Details).',
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;
    case 'claude_remote_control':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: ctx.remoteURL ? 'Claude RC ↗' : 'Claude Code ↗',
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.remoteURL || 'https://claude.ai/code',
        copyText: ctx.sshAttachCmd,
        hint: ctx.remoteURL
          ? 'Opens captured Claude Remote Control session link (routes to Claude app on Android/iOS).'
          : 'Opens claude.ai/code Remote Control list (session URL pending capture).',
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;
    case 'codex_remote_control':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: 'Codex RC ↗',
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.remoteURL || 'https://chatgpt.com',
        copyText: ctx.sshAttachCmd,
        hint: 'Opens ChatGPT / Codex Remote Control.',
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;
    case 'rex_terminal':
      return {
        kind: 'terminal',
        platform: ctx.platform,
        label: resolveRexTerminalLabel(ctx.platform),
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.sshHref,
        copyText: ctx.sshAttachCmd,
        hint: resolveRexTerminalHint(ctx.platform),
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;

    default:
      return {
        kind: 'terminal',
        platform: ctx.platform,
        label: 'Attach',
        appUrl: '',
        appLabel: '',
        url: ctx.sshHref,
        copyText: ctx.sshAttachCmd,
        hint: 'Copy SSH attach command or open ssh:// URI.',
        rexTarget: null,
      } satisfies ResolvedSessionDeepLink;
  }
}

export function hostPrefixForPlatform(plat: string) {
  if (plat === 'ios' || plat === 'macos') {
    return 'Rex host';
  }

  if (plat === 'android') {
    return 'RexPocket host';
  }

  return 'Rex / RexPocket host';
}

export function openRexAppNotice(linkInfo: ResolvedSessionDeepLink) {
  if (!linkInfo.appUrl.startsWith('rex://')) {
    return;
  }

  const rex = linkInfo.rexTarget;

  if (rex?.session) {
    void appStore.copyText(rex.session);
    appStore.toast(`Opening Rex — ${rex.session} on ${rex.host || 'host'}`, 'ok');
  } else {
    appStore.toast(`Opening Rex on ${rex?.host || 'host'}`, 'ok');
  }
}
