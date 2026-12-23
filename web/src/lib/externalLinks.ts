import { type ClientPlatform, detectClientPlatform } from './chat/sessionsDeepLink';
import {
  getArrayProp,
  getObjectProp,
  getStringProp,
  isJsonObject,
  isString,
  type JsonValue,
} from './decode';

export const PREFER_NATIVE_APP_KEY = 'fleet:prefer-native-app-links';

const MAX_EXTERNAL_LINK_RUNES = 2048;
const ALLOWED_REL = new Set(['source', 'thread', 'web', 'related']);
const ALLOWED_PLATFORMS = new Set(['default', 'macos', 'ios', 'android']);
const SLACK_ALLOWED_HOSTS = new Set(['channel', 'open', 'user']);
const DEFAULT_PREFER_APP_PROVIDERS = new Set(['slack']);
const MOBILE_DEFAULT_PREFER_APP_PROVIDERS = new Set(['gmail']);

export interface ExternalLink {
  rel?: string;
  provider?: string;
  label?: string;
  url?: string;
  app_urls?: Record<string, string>;
}

export interface ResolvedExternalLink {
  rel: string;
  provider: string;
  label: string;
  primaryHref: string;
  isNativeApp: boolean;
  webHref: string;
  appHref: string;
  title: string;
}

function trimSpacesOnly(raw: string | null | undefined) {
  return (raw ?? '').replace(/^ +| +$/g, '');
}

function hasControlOrWhitespace(s: string) {
  for (let i = 0; i < s.length; i += 1) {
    const code = s.charCodeAt(i);

    if (code <= 32 || code === 127) {
      return true;
    }
  }

  return false;
}

/**
 * Validate and sanitize an outbound https:// web URL (<= 2048 runes, non-empty host).
 */
export function sanitizeExternalWebUrl(raw: string | null | undefined) {
  const trimmed = trimSpacesOnly(raw);

  if (!trimmed || trimmed.length > MAX_EXTERNAL_LINK_RUNES || hasControlOrWhitespace(trimmed)) {
    return '';
  }

  try {
    const parsed = new URL(trimmed);

    if (parsed.protocol.toLowerCase() !== 'https:' || !parsed.hostname) {
      return '';
    }

    return parsed.toString();
  } catch {
    return '';
  }
}

function isAllowedMessagingAppUri(parsed: URL, trimmed: string) {
  if (/[?&]body=/i.test(trimmed) || parsed.searchParams.has('body')) {
    return false;
  }

  return Boolean(parsed.hostname || parsed.pathname.replace(/^\/+/, ''));
}

function isValidGmailIntentFallback(enc: string) {
  if (!enc || enc.includes('+')) {
    return false;
  }

  try {
    const safeFb = sanitizeExternalWebUrl(decodeURIComponent(enc));

    return Boolean(safeFb && new URL(safeFb).hostname.toLowerCase() === 'mail.google.com');
  } catch {
    return false;
  }
}

function extractGmailIntentInner(hash: string) {
  let frag = hash.startsWith('#') ? hash.slice(1) : '';

  if (frag.endsWith(';')) {
    frag = frag.slice(0, -1);
  }

  if (!(frag.startsWith('Intent;') && frag.endsWith(';end'))) {
    return '';
  }

  return frag.slice('Intent;'.length, -';end'.length);
}

function isValidGmailIntentTokens(inner: string) {
  let hasHttps = false;
  let hasGmailPkg = false;
  let hasFallback = false;

  for (const tok of inner.split(';')) {
    if (tok === 'scheme=https') {
      hasHttps = true;
    } else if (tok === 'package=com.google.android.gm') {
      hasGmailPkg = true;
    } else if (tok.startsWith('S.browser_fallback_url=') && !hasFallback) {
      if (!isValidGmailIntentFallback(tok.slice('S.browser_fallback_url='.length))) {
        return false;
      }

      hasFallback = true;
    } else {
      return false;
    }
  }

  return hasHttps && hasGmailPkg;
}

function isAllowedGmailAndroidIntentUrl(parsed: URL) {
  const validBase =
    parsed.protocol.toLowerCase() === 'intent:' &&
    !(parsed.username || parsed.password || parsed.port) &&
    parsed.hostname.toLowerCase() === 'mail.google.com' &&
    parsed.pathname.startsWith('/mail');

  if (!validBase) {
    return false;
  }

  const inner = extractGmailIntentInner(parsed.hash);

  return Boolean(inner && isValidGmailIntentTokens(inner));
}

function isAllowedParsedAppUrl(parsed: URL, trimmed: string) {
  const proto = parsed.protocol.toLowerCase();
  const host = parsed.hostname.toLowerCase();

  switch (proto) {
    case 'slack:':
      return SLACK_ALLOWED_HOSTS.has(host);
    case 'obsidian:':
    case 'rexpocket:':
      return host === 'open';
    case 'rex:':
    case 'googlegmail:':
      return Boolean(host || parsed.pathname);
    case 'intent:':
      return isAllowedGmailAndroidIntentUrl(parsed);
    case 'sms:':
    case 'imessage:':
      return isAllowedMessagingAppUri(parsed, trimmed);
    case 'sgnl:':
      return Boolean(host);
    default:
      return false;
  }
}

/**
 * Validate an allowlisted native desktop/mobile deep-link URI scheme.
 */
export function sanitizeExternalAppUrl(raw: string | null | undefined) {
  const trimmed = trimSpacesOnly(raw);

  if (!trimmed || trimmed.length > MAX_EXTERNAL_LINK_RUNES || hasControlOrWhitespace(trimmed)) {
    return '';
  }

  if (trimmed.toLowerCase().startsWith('message://')) {
    return trimmed.slice('message://'.length) ? trimmed : '';
  }

  try {
    const parsed = new URL(trimmed);

    return isAllowedParsedAppUrl(parsed, trimmed) ? trimmed : '';
  } catch {
    return '';
  }
}

export function providerShortLabel(provider: string) {
  switch (provider.trim().toLowerCase()) {
    case 'slack':
      return 'Slack';
    case 'github':
      return 'GitHub';
    case 'gmail':
      return 'Gmail';
    case 'mail':
      return 'Mail';
    case 'imessage':
      return 'Messages';
    case 'signal':
      return 'Signal';
    case 'gmessages':
      return 'Messages';
    case 'obsidian':
      return 'Obsidian';
    case 'bluesky':
      return 'Bluesky';
    case 'x':
      return 'X';
    case 'linear':
      return 'Linear';
    case 'calendar':
      return 'Calendar';
    default:
      return 'Link';
  }
}

function sanitizeAppUrlsMap(raw: JsonValue | undefined) {
  if (!isJsonObject(raw)) {
    return undefined;
  }

  const out: Record<string, string> = {};
  let count = 0;

  for (const [key, val] of Object.entries(raw)) {
    const plat = key.trim().toLowerCase();

    if (!(ALLOWED_PLATFORMS.has(plat) && isString(val))) {
      continue;
    }

    const clean = sanitizeExternalAppUrl(val);

    if (clean) {
      out[plat] = clean;
      count += 1;
    }
  }

  return count > 0 ? out : undefined;
}

function decodeOneExternalLink(item: JsonValue) {
  if (!isJsonObject(item)) {
    return null;
  }

  const webUrl = sanitizeExternalWebUrl(getStringProp(item, 'url'));
  const appUrls = sanitizeAppUrlsMap(getObjectProp(item, 'app_urls') ?? undefined);

  if (!(webUrl || appUrls)) {
    return null;
  }

  const rawRel = getStringProp(item, 'rel').trim().toLowerCase();
  const rel = ALLOWED_REL.has(rawRel) ? rawRel : 'related';
  const provider = getStringProp(item, 'provider').trim().toLowerCase() || 'web';
  const label = getStringProp(item, 'label').trim().slice(0, 40) || providerShortLabel(provider);

  const entry: ExternalLink = { rel, provider, label };

  if (webUrl) {
    entry.url = webUrl;
  }

  if (appUrls) {
    entry.app_urls = appUrls;
  }

  return entry;
}

/**
 * Decode and sanitize an unknown JSON array of fleet.event.v1 EventLink entries.
 */
export function decodeExternalLinks(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    return undefined;
  }

  const out: ExternalLink[] = [];

  for (const item of raw) {
    const entry = decodeOneExternalLink(item);

    if (!entry) {
      continue;
    }

    out.push(entry);

    if (out.length >= 5) {
      break;
    }
  }

  return out.length > 0 ? out : undefined;
}

/**
 * Decode external_links property from a parent JSON object safely without casts.
 */
export function readExternalLinksProp(obj: JsonValue | undefined, key = 'external_links') {
  if (!isJsonObject(obj)) {
    return undefined;
  }

  return decodeExternalLinks(getArrayProp(obj, key));
}

export function readPreferNativeAppLinks() {
  try {
    if (typeof localStorage === 'undefined') {
      return undefined;
    }

    const raw = localStorage.getItem(PREFER_NATIVE_APP_KEY);

    if (raw === '1') {
      return true;
    }

    if (raw === '0') {
      return false;
    }

    return undefined;
  } catch {
    return undefined;
  }
}

export function writePreferNativeAppLinks(prefer: boolean | undefined) {
  try {
    if (typeof localStorage === 'undefined') {
      return;
    }

    if (prefer === true) {
      localStorage.setItem(PREFER_NATIVE_APP_KEY, '1');
    } else if (prefer === false) {
      localStorage.setItem(PREFER_NATIVE_APP_KEY, '0');
    } else {
      localStorage.removeItem(PREFER_NATIVE_APP_KEY);
    }
  } catch {
    return;
  }
}

function pickPlatformAppHref(
  appUrls: Record<string, string> | undefined,
  platform: ClientPlatform
) {
  if (!appUrls) {
    return '';
  }

  if (platform !== 'other') {
    const platHref = sanitizeExternalAppUrl(appUrls[platform]);

    if (platHref) {
      return platHref;
    }
  }

  return sanitizeExternalAppUrl(appUrls.default);
}

function defaultPreferAppFor(provider: string, platform: ClientPlatform) {
  if (DEFAULT_PREFER_APP_PROVIDERS.has(provider)) {
    return true;
  }

  return (
    (platform === 'ios' || platform === 'android') &&
    MOBILE_DEFAULT_PREFER_APP_PROVIDERS.has(provider)
  );
}

/**
 * Resolve one ExternalLink for the active browser/OS platform into primary and alternate anchors.
 */
export function resolveExternalLink(
  link: ExternalLink,
  opts: { preferApp?: boolean; platform?: ClientPlatform } = {}
) {
  const platform = opts.platform ?? detectClientPlatform();
  const webHref = sanitizeExternalWebUrl(link.url);
  const appHref = pickPlatformAppHref(link.app_urls, platform);

  if (!(webHref || appHref)) {
    return null;
  }

  const provider = (link.provider || '').trim().toLowerCase() || 'web';
  const preferApp = opts.preferApp ?? defaultPreferAppFor(provider, platform);
  const rel = (link.rel || '').trim().toLowerCase() || 'related';
  const label = (link.label || '').trim().slice(0, 40) || providerShortLabel(provider);
  const useAppPrimary = Boolean(appHref && (preferApp || !webHref));
  const primaryHref = useAppPrimary ? appHref : webHref;

  return {
    rel,
    provider,
    label,
    primaryHref,
    isNativeApp: useAppPrimary,
    webHref,
    appHref,
    title: useAppPrimary ? `Open in ${providerShortLabel(provider)} app` : webHref,
  } satisfies ResolvedExternalLink;
}

function parseSlackArchiveUrl(raw: string) {
  if (!raw) {
    return null;
  }

  try {
    const parsed = new URL(raw);
    const host = parsed.hostname.toLowerCase();

    if (host !== 'slack.com' && !host.endsWith('.slack.com')) {
      return null;
    }

    const segs = parsed.pathname.split('/').filter(Boolean);

    if (segs.length < 2 || segs[0] !== 'archives') {
      return null;
    }

    return {
      channelKey: `${host}/${segs[1]}`,
      hasMessage: Boolean(segs[2]),
    };
  } catch {
    return null;
  }
}

export function resolveExternalLinks(
  links: readonly ExternalLink[] | undefined,
  opts: { preferApp?: boolean; platform?: ClientPlatform } = {}
) {
  if (!links || links.length === 0) {
    return [];
  }

  const out: ResolvedExternalLink[] = [];

  for (const link of links) {
    const resolved = resolveExternalLink(link, opts);

    if (resolved) {
      out.push(resolved);
    }
  }

  const coveredSlackChannels = new Set<string>();

  for (const item of out) {
    if (item.provider !== 'slack') {
      continue;
    }

    const parsed = parseSlackArchiveUrl(item.webHref);

    if (parsed && (parsed.hasMessage || Boolean(item.appHref))) {
      coveredSlackChannels.add(parsed.channelKey);
    }
  }

  if (coveredSlackChannels.size === 0) {
    return out;
  }

  return out.filter((item) => {
    if (item.provider !== 'slack' || item.appHref) {
      return true;
    }

    const parsed = parseSlackArchiveUrl(item.webHref);

    return !(parsed && !parsed.hasMessage && coveredSlackChannels.has(parsed.channelKey));
  });
}
