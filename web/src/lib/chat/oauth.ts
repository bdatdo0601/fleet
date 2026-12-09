import {
  getStringProp,
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonValue,
  toJsonValue,
} from '../decode';
import {
  buildMCPOAuthRedirectURI,
  createInitialMCPOAuthState,
  defaultApi,
  type MCPOAuthApiFn,
  type MCPOAuthCardData,
  type MCPOAuthCardState,
  type MCPOAuthDonePayload,
  type MCPOAuthExchangeResult,
  type MCPOAuthPasteResult,
  type MCPOAuthRedirectMode,
  type MCPOAuthRedirectOptions,
  type MCPOAuthServerSummary,
  type MCPOAuthStartOptions,
  type MCPOAuthStartResponse,
  type MCPOAuthStartResult,
  type MCPOAuthStatusSummary,
  type MCPOAuthToastFn,
  type MCPOAuthToastKind,
  parseMCPOAuthPaste,
  readWindowLocation,
} from './oauthFormat';

export {
  buildMCPOAuthRedirectURI,
  createInitialMCPOAuthState,
  type MCPOAuthApiFn,
  type MCPOAuthCardData,
  type MCPOAuthCardState,
  type MCPOAuthDonePayload,
  type MCPOAuthExchangeResult,
  type MCPOAuthPasteResult,
  type MCPOAuthRedirectMode,
  type MCPOAuthRedirectOptions,
  type MCPOAuthServerSummary,
  type MCPOAuthStartOptions,
  type MCPOAuthStartResponse,
  type MCPOAuthStartResult,
  type MCPOAuthStatusSummary,
  type MCPOAuthToastFn,
  type MCPOAuthToastKind,
  parseMCPOAuthPaste,
};

let registeredToastHandler: MCPOAuthToastFn | null = null;

export function setMCPOAuthToastHandler(fn: MCPOAuthToastFn | null) {
  registeredToastHandler = fn;
}

function isToastHandler(fn: MCPOAuthToastFn | null | undefined): fn is MCPOAuthToastFn {
  return typeof fn === 'function';
}

function emitToast(message: string, kind: MCPOAuthToastKind, toastFn?: MCPOAuthToastFn) {
  const handler = toastFn || registeredToastHandler;

  if (isToastHandler(handler)) {
    handler(message, kind);
  }
}

function hasWindowOpen(win: Window): win is Window {
  return typeof win.open === 'function';
}

interface MaybeReplaceLocation {
  replace?: (url: string) => void;
  href: string;
}

function hasLocationReplace(
  loc: MaybeReplaceLocation
): loc is MaybeReplaceLocation & { replace: (url: string) => void } {
  return typeof loc.replace === 'function';
}

function closePopupSafely(popup: Window | null) {
  if (!popup || popup.closed) {
    return false;
  }

  try {
    popup.close();

    return true;
  } catch {
    return false;
  }
}

function clearPopupOpener(popup: Window) {
  try {
    popup.opener = null;

    return true;
  } catch {
    return false;
  }
}

function navigatePopup(popup: Window, url: string) {
  clearPopupOpener(popup);

  try {
    const loc: MaybeReplaceLocation = popup.location;

    if (hasLocationReplace(loc)) {
      loc.replace(url);
    } else {
      loc.href = url;
    }

    return false;
  } catch {
    return true;
  }
}

function warnIfInsecureOAuth(
  srvName: string,
  isHTTPS: boolean,
  isLocal: boolean,
  opts: MCPOAuthStartOptions
) {
  if (
    opts.warnIfInsecure &&
    !isHTTPS &&
    !isLocal &&
    !opts.explicitRedirectURI &&
    opts.mode !== 'loopback'
  ) {
    emitToast(
      `Google Web OAuth requires an HTTPS fleet tls domain, or run: fleet assistant mcp-auth ${srvName}`,
      'warn',
      opts.toastFn
    );
  }
}

/**
 * Initiate an MCP OAuth flow and open the authorize URL safely without triggering popup blockers.
 */
export async function startMCPOAuth(server: string, opts: MCPOAuthStartOptions = {}) {
  const srvName = server.trim();

  if (!srvName) {
    throw new Error('MCP server name is missing');
  }

  const apiFn = opts.apiFn || defaultApi;
  const loc = readWindowLocation();
  const isHTTPS = loc?.protocol === 'https:';
  const isLocal = loc?.hostname === 'localhost' || loc?.hostname === '127.0.0.1';

  const redirectURI = buildMCPOAuthRedirectURI({
    explicitRedirectURI: opts.explicitRedirectURI,
    preferOriginRedirect: opts.preferOriginRedirect,
    mode: opts.mode,
  });

  warnIfInsecureOAuth(srvName, isHTTPS, isLocal, opts);

  const canOpen = typeof window !== 'undefined' && hasWindowOpen(window);
  const popup = canOpen ? window.open('', '_blank') : null;
  let startRes: MCPOAuthStartResponse;

  try {
    startRes = await apiFn<MCPOAuthStartResponse>(
      'POST',
      `/v1/assistant/mcp/${encodeURIComponent(srvName)}/oauth/start`,
      { redirect_uri: redirectURI }
    );
  } catch (err) {
    closePopupSafely(popup);
    throw err;
  }

  let popupBlocked = canOpen && !popup;

  if (startRes.authorize_url && popup && !popup.closed) {
    popupBlocked = navigatePopup(popup, startRes.authorize_url);
  }

  return {
    startRes,
    isHTTPS,
    isLocal,
    redirectURI,
    popupBlocked,
  } satisfies MCPOAuthStartResult;
}

type OAuthSubscriber = (payload: MCPOAuthDonePayload) => void;

const oauthSubscribers = new Set<OAuthSubscriber>();
let oauthChannel: BroadcastChannel | null = null;
let oauthWindowListener: ((ev: MessageEvent) => void) | null = null;
let lastEventSig = '';
let lastEventTime = 0;

function parseOAuthDonePayload(payload: JsonValue) {
  if (!isJsonObject(payload)) {
    return null;
  }

  if (getStringProp(payload, 'type') !== 'fleet-mcp-oauth-done') {
    return null;
  }

  return {
    type: 'fleet-mcp-oauth-done',
    server: isString(payload.server) ? payload.server : undefined,
    ok: isBoolean(payload.ok) ? payload.ok : undefined,
    tool_count: isNumber(payload.tool_count) ? payload.tool_count : undefined,
    error: isString(payload.error) ? payload.error : undefined,
    test_error: isString(payload.test_error) ? payload.test_error : undefined,
  } satisfies MCPOAuthDonePayload;
}

function notifySubscriberSafely(fn: OAuthSubscriber, payload: MCPOAuthDonePayload) {
  try {
    fn(payload);

    return true;
  } catch {
    return false;
  }
}

function handleOAuthCompletionPayload(payload: JsonValue, toastFn?: MCPOAuthToastFn) {
  const p = parseOAuthDonePayload(payload);

  if (!p) {
    return;
  }

  const sig = JSON.stringify([p.server || '', Boolean(p.ok), p.tool_count || 0, p.error || '']);
  const now = Date.now();

  if (sig === lastEventSig && now - lastEventTime < 1500) {
    return;
  }

  lastEventSig = sig;
  lastEventTime = now;

  if (p.ok) {
    emitToast(
      `Connected OAuth for ${p.server || 'MCP'} (${p.tool_count || 0} tools)`,
      'ok',
      toastFn
    );
  } else if (p.error) {
    emitToast(p.error, 'error', toastFn);
  }

  for (const fn of [...oauthSubscribers]) {
    notifySubscriberSafely(fn, p);
  }
}

function hasWindowEventListeners(win: Window): win is Window {
  return (
    typeof win.addEventListener === 'function' && typeof win.removeEventListener === 'function'
  );
}

function attachOAuthTransport(toastFn?: MCPOAuthToastFn) {
  if (!oauthChannel && typeof BroadcastChannel !== 'undefined') {
    oauthChannel = new BroadcastChannel('fleet-mcp-oauth');
    oauthChannel.addEventListener('message', (ev: MessageEvent) => {
      handleOAuthCompletionPayload(toJsonValue(ev.data), toastFn);
    });
  }

  if (!oauthWindowListener && typeof window !== 'undefined' && hasWindowEventListeners(window)) {
    oauthWindowListener = (ev: MessageEvent) => {
      if (ev.origin !== window.location.origin) {
        return;
      }

      handleOAuthCompletionPayload(toJsonValue(ev.data), toastFn);
    };

    window.addEventListener('message', oauthWindowListener);
  }
}

function detachOAuthTransportIfIdle() {
  if (oauthSubscribers.size > 0) {
    return;
  }

  if (oauthChannel) {
    oauthChannel.close();
    oauthChannel = null;
  }

  if (oauthWindowListener && typeof window !== 'undefined' && hasWindowEventListeners(window)) {
    window.removeEventListener('message', oauthWindowListener);
    oauthWindowListener = null;
  }
}

/**
 * Subscribe to consolidated MCP OAuth completion events via BroadcastChannel + postMessage fallback.
 */
export function subscribeMCPOAuthDone(
  fn: OAuthSubscriber,
  opts: { toastFn?: MCPOAuthToastFn } = {}
) {
  oauthSubscribers.add(fn);
  attachOAuthTransport(opts.toastFn);

  return () => {
    oauthSubscribers.delete(fn);
    detachOAuthTransportIfIdle();
  };
}

/**
 * Exchange an authorization code for OAuth tokens on an MCP server.
 */
export function completeMCPOAuthExchange(
  server: string,
  state: string,
  code: string,
  apiFn: MCPOAuthApiFn = defaultApi
) {
  return apiFn<MCPOAuthExchangeResult>(
    'POST',
    `/v1/assistant/mcp/${encodeURIComponent(server)}/oauth/exchange`,
    { state, code }
  );
}

/**
 * Disconnect OAuth credentials for an MCP server.
 */
export async function disconnectMCPOAuth(server: string, apiFn: MCPOAuthApiFn = defaultApi) {
  await apiFn('DELETE', `/v1/assistant/mcp/${encodeURIComponent(server)}/oauth`);
}

/**
 * Fetch live OAuth configuration and connection status for a specific MCP server.
 */
export async function fetchMCPOAuthLiveStatus(server: string, apiFn: MCPOAuthApiFn = defaultApi) {
  if (!server) {
    return null;
  }

  const res = await apiFn<{
    servers?: MCPOAuthServerSummary[];
    statuses?: MCPOAuthStatusSummary[];
  }>('GET', '/v1/assistant/mcp');

  const srv = (res.servers || []).find((s) => s.name === server);
  const st = (res.statuses || []).find((s) => s.name === server);

  if (!srv) {
    return null;
  }

  return { server: srv, status: st };
}
