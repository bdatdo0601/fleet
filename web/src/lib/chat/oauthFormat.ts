import {
  getStringProp,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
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

export class OAuthHttpError extends Error {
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

export async function defaultApi<T = JsonObject>(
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

export function readWindowLocation() {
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
