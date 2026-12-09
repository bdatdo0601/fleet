import {
  getStringProp,
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
  toJsonValue,
} from '../decode';

export type MCPOAuthRedirectMode = 'auto' | 'loopback' | 'web';

export type MCPOAuthToastKind = 'ok' | 'warn' | 'error' | 'info';

export type MCPOAuthToastFn = (message: string, kind: MCPOAuthToastKind) => void;

export type MCPOAuthApiFn = <T = JsonObject>(
  method: string,
  path: string,
  body?: JsonValue | Record<never, never>
) => Promise<T>;

export interface MCPOAuthPasteResult {
  code?: string;
  state?: string;
  error?: string;
}

export interface MCPOAuthRedirectOptions {
  explicitRedirectURI?: string;
  mode?: string;
  preferOriginRedirect?: boolean;
  protocol?: string;
  hostname?: string;
  origin?: string;
}

export interface MCPOAuthStartResponse {
  authorize_url?: string;
  state?: string;
  [key: string]: JsonValue | undefined;
}

export interface MCPOAuthStartOptions {
  explicitRedirectURI?: string;
  preferOriginRedirect?: boolean;
  mode?: string;
  warnIfInsecure?: boolean;
  apiFn?: MCPOAuthApiFn;
  toastFn?: MCPOAuthToastFn;
}

export interface MCPOAuthStartResult {
  startRes: MCPOAuthStartResponse;
  isHTTPS: boolean;
  isLocal: boolean;
  redirectURI: string;
  popupBlocked: boolean;
}

export interface MCPOAuthDonePayload {
  type: 'fleet-mcp-oauth-done';
  server?: string;
  ok?: boolean;
  tool_count?: number;
  error?: string;
  test_error?: string;
}

export interface MCPOAuthCardData {
  server?: string;
  name?: string;
  server_name?: string;
  provider?: string;
  scopes?: string[];
  redirect_uri?: string;
  cli_command?: string;
  authorized?: boolean;
  url?: string;
  expires_at?: string;
}

export interface MCPOAuthCardState {
  server: string;
  provider: string;
  scopes: string[];
  explicitRedirectURI: string;
  cliCommand: string;
  authorized: boolean;
  activeState: string;
  redirectMode: MCPOAuthRedirectMode;
  oauthDisabledReason: string;
  url: string;
  detailText: string;
  authorizeURL: string;
  popupBlocked: boolean;
  manualBoxOpen: boolean;
  linkRowVisible: boolean;
}

export interface MCPOAuthExchangeResult {
  authorized?: boolean;
  tool_count?: number;
  test_error?: string;
}

export interface MCPOAuthServerSummary {
  name: string;
  url?: string;
  transport?: string;
  oauth?: {
    enabled?: boolean;
    provider?: string;
    scopes?: string[];
    redirect_uri?: string;
  } | null;
}

export interface MCPOAuthStatusSummary {
  name: string;
  oauth_authorized?: boolean;
  oauth_expires_at?: string;
  tool_count?: number;
  error?: string;
}

class OAuthHttpError extends Error {
  status: number;
  data: JsonObject | null;

  constructor(message: string, status: number, data: JsonObject | null) {
    super(message);
    this.name = 'OAuthHttpError';
    this.status = status;
    this.data = data;
  }
}

function parseJsonObjectResponse(text: string) {
  if (!text) {
    return null;
  }

  try {
    return readJsonObject(parseJsonValue(text));
  } catch {
    return null;
  }
}

async function defaultApi<T = JsonObject>(
  method: string,
  path: string,
  body?: JsonValue | Record<never, never>
) {
  const headers: { [key: string]: string } = {};

  const fetchOpts: RequestInit = {
    method,
    headers,
    credentials: 'same-origin',
  };

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    fetchOpts.body = JSON.stringify(body);
  }

  const resp = await fetch(path, fetchOpts);
  const text = await resp.text();
  const data = parseJsonObjectResponse(text);

  if (!resp.ok) {
    const errField = getStringProp(data, 'error');
    const reasonField = getStringProp(data, 'reason');

    const msg =
      errField && reasonField
        ? `${errField}: ${reasonField}`
        : reasonField || errField || `${resp.status} ${resp.statusText}`;

    throw new OAuthHttpError(msg, resp.status, data);
  }

  // WARNING: JSON payload layout is governed by the backend endpoint contract for T.
  return data as T;
}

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

function parseOAuthCallbackURL(txt: string) {
  try {
    const u = new URL(txt);
    const err = (u.searchParams.get('error') || '').trim();
    const errDesc = (u.searchParams.get('error_description') || '').trim();

    if (err) {
      return { error: errDesc || err } satisfies MCPOAuthPasteResult;
    }

    const code = (u.searchParams.get('code') || '').trim();
    const state = (u.searchParams.get('state') || '').trim();

    if (code) {
      return { code, state } satisfies MCPOAuthPasteResult;
    }

    return null;
  } catch {
    return null;
  }
}

/**
 * Parse a pasted OAuth callback URL or raw authorization code.
 */
export function parseMCPOAuthPaste(raw: string | null | undefined) {
  const txt = (raw ?? '').trim();

  if (!txt) {
    const emptyResult: MCPOAuthPasteResult = { code: '' };

    return emptyResult;
  }

  const result: MCPOAuthPasteResult = parseOAuthCallbackURL(txt) ?? { code: txt };

  return result;
}

function readWindowLocation() {
  if (typeof window === 'undefined') {
    return null;
  }

  return window.location;
}

/**
 * Resolve the OAuth redirect URI for web callback vs desktop loopback fallback.
 */
export function buildMCPOAuthRedirectURI(opts: MCPOAuthRedirectOptions = {}) {
  const explicit = (opts.explicitRedirectURI ?? '').trim();

  if (explicit) {
    return explicit;
  }

  const loc = readWindowLocation();
  const protocol = opts.protocol ?? loc?.protocol ?? '';
  const hostname = opts.hostname ?? loc?.hostname ?? '';
  const origin = opts.origin ?? loc?.origin ?? '';

  if (opts.mode === 'loopback') {
    return 'http://127.0.0.1:8765/oauth2callback';
  }

  if (opts.mode === 'web' && origin) {
    return `${origin}/v1/assistant/mcp/oauth/callback`;
  }

  const isHTTPS = protocol === 'https:';
  const isLocal = hostname === 'localhost' || hostname === '127.0.0.1';

  if (isHTTPS || isLocal || opts.preferOriginRedirect) {
    return `${origin}/v1/assistant/mcp/oauth/callback`;
  }

  return 'http://127.0.0.1:8765/oauth2callback';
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
 * Create initial typed state for an MCP OAuth card component.
 */
export function createInitialMCPOAuthState(data: MCPOAuthCardData) {
  const server = (data.server || data.name || data.server_name || '').trim();

  return {
    server,
    provider: (data.provider || '').toLowerCase(),
    scopes: Array.isArray(data.scopes) ? data.scopes : [],
    explicitRedirectURI: (data.redirect_uri || '').trim(),
    cliCommand: data.cli_command || (server ? `fleet assistant mcp-auth ${server}` : ''),
    authorized: Boolean(data.authorized),
    activeState: '',
    redirectMode: 'auto',
    oauthDisabledReason: '',
    url: data.url || '',
    detailText: data.expires_at ? `Expires: ${data.expires_at}` : '',
    authorizeURL: '',
    popupBlocked: false,
    manualBoxOpen: false,
    linkRowVisible: false,
  } satisfies MCPOAuthCardState;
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
