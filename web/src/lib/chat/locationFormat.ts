import type { JsonObject, JsonValue } from '../decode';

export const LOCATION_OPT_IN_KEY = 'fleet_chat_location_opt_in';
export const LOCATION_CACHE_KEY = 'fleet_chat_location_cache';
export const DEFAULT_LOCATION_CACHE_MAX_AGE_MS = 10 * 60 * 1000;

export type LocationPrecision = 'coarse' | 'exact';

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export interface GeolocationPositionLike {
  coords: {
    latitude: number;
    longitude: number;
    accuracy: number;
  };
}

export interface GeolocationErrorLike {
  message?: string;
}

export interface GeolocationWindowLike {
  isSecureContext?: boolean;
  navigator?: {
    geolocation?: {
      getCurrentPosition(
        successCallback: (pos: GeolocationPositionLike) => void,
        errorCallback?: (err: GeolocationErrorLike) => void,
        options?: { enableHighAccuracy?: boolean; maximumAge?: number; timeout?: number }
      ): void;
    };
  };
}

export interface RawClientLocation {
  lat?: number | string | null;
  lng?: number | string | null;
  accuracy_m?: number | string | null;
  precision?: string | null;
  source?: string | null;
  label?: string | null;
  captured_at?: string | null;
  timezone?: string | null;
  saved_at_ms?: number;
}

export interface ClientLocation {
  precision: LocationPrecision;
  source: string;
  label?: string;
  captured_at?: string;
  lat?: number;
  lng?: number;
  accuracy_m?: number;
  timezone?: string;
  saved_at_ms?: number;
}

export interface ServerLocationResolved {
  available?: boolean;
  status?: string;
  precision?: string;
  timezone?: string;
  location?: Partial<ClientLocation> | null;
  resolved?: ServerLocationResolved | null;
}

export interface ClientContextPayload {
  timezone?: string;
  location?: ClientLocation;
}

export interface LocationButtonState {
  active: boolean;
  text: string;
  title: string;
}

export type LocationToastKind = 'ok' | 'warn' | 'error' | 'info';

export type LocationApiFn = <T = JsonObject>(
  method: string,
  path: string,
  body?: JsonValue | Partial<ClientLocation>,
  opts?: { signal?: AbortSignal | null }
) => Promise<T>;

export interface ChatLocationState {
  optIn: boolean;
  precision: LocationPrecision;
  supported: boolean;
  cached: ClientLocation | null;
  serverResolved: ServerLocationResolved | null;
  button: LocationButtonState;
  cityLabel: string;
  timezone: string;
}

export interface ChatLocationControllerOptions {
  isEventsFeed?: boolean;
  initialPrecision?: string;
  signal?: AbortSignal | null;
  sendMessage?: (prompt: string) => Promise<void> | void;
  storage?: StorageLike | null;
  win?: GeolocationWindowLike | null;
  apiFn?: LocationApiFn;
  onStateChange?: (state: ChatLocationState) => void;
  onToast?: (message: string, kind: LocationToastKind) => void;
  onOpenModal?: (mode: 'opt-in' | 'active', followUpPrompt: string) => void;
}

export interface ChatLocationController {
  getState(): ChatLocationState;
  syncLocationButton(): LocationButtonState;
  fetchLocationStatus(): Promise<void>;
  syncLocationToServer(loc: Partial<ClientLocation>): Promise<ServerLocationResolved | null>;
  acquireQuickLocationForSend(): Promise<ClientLocation | null>;
  enableGPSLocation(followUpPrompt?: string): Promise<ClientLocation | null>;
  setManualLocation(label: string, followUpPrompt?: string): Promise<ServerLocationResolved | null>;
  refreshLocation(): Promise<ClientLocation | null>;
  disableAndClearLocation(): Promise<void>;
  openLocationModal(followUpPrompt?: string): void;
  handleLocationUpdated(data: ServerLocationResolved | null | undefined): void;
  getPrecision(): LocationPrecision;
  getServerResolved(): ServerLocationResolved | null;
  browserTimezone(): string;
}

export type GeolocationCapableWindow = GeolocationWindowLike & {
  navigator: {
    geolocation: NonNullable<NonNullable<GeolocationWindowLike['navigator']>['geolocation']>;
  };
};

export function defaultStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

export function defaultWindow() {
  return typeof window !== 'undefined' ? window : null;
}

export function normalizePrecision(precision: string | null | undefined) {
  const norm: LocationPrecision = (precision || '').toLowerCase() === 'exact' ? 'exact' : 'coarse';

  return norm;
}

/**
 * Round a numeric coordinate to coarse (~1 km) or exact (~11 m) decimal precision.
 */
export function roundCoord(val: number | string | null | undefined, precision: string = 'coarse') {
  if (val === null || val === undefined || val === '') {
    return null;
  }

  const num = Number(val);

  if (!Number.isFinite(num)) {
    return null;
  }

  const factor = precision.toLowerCase() === 'exact' ? 10_000 : 100;

  return Math.round(num * factor) / factor;
}

export function hasGeolocationApi(
  win: GeolocationWindowLike | null | undefined
): win is GeolocationCapableWindow {
  return Boolean(
    win &&
      win.isSecureContext !== false &&
      win.navigator?.geolocation &&
      typeof win.navigator.geolocation.getCurrentPosition === 'function'
  );
}

/**
 * Return true when the current window supports secure geolocation access.
 */
export function isGeolocationAvailable(win: GeolocationWindowLike | null = defaultWindow()) {
  return hasGeolocationApi(win);
}

function applyQuantizedCoords(
  out: ClientLocation,
  raw: RawClientLocation,
  prec: LocationPrecision
) {
  const hasLat = raw.lat !== undefined && raw.lat !== null && raw.lat !== '';
  const hasLng = raw.lng !== undefined && raw.lng !== null && raw.lng !== '';

  if (!(hasLat && hasLng)) {
    return Boolean(out.label);
  }

  const qLat = roundCoord(raw.lat, prec);
  const qLng = roundCoord(raw.lng, prec);

  if (qLat === null || qLng === null || qLat < -90 || qLat > 90 || qLng < -180 || qLng > 180) {
    return Boolean(out.label);
  }

  out.lat = qLat;
  out.lng = qLng;
  const rawAcc = Number(raw.accuracy_m);

  if (prec === 'coarse') {
    out.accuracy_m =
      Number.isFinite(rawAcc) && rawAcc > 0 ? Math.max(1100, Math.round(rawAcc)) : 1100;
  } else if (Number.isFinite(rawAcc) && rawAcc > 0) {
    out.accuracy_m = Math.round(rawAcc);
  }

  return true;
}

/**
 * Quantize raw coordinates and metadata into a ClientLocation respecting precision.
 */
export function quantizeClientLocation(
  raw: RawClientLocation | null | undefined,
  precision: string = 'coarse'
) {
  if (!raw) {
    return null;
  }

  const prec = normalizePrecision(precision);

  const out: ClientLocation = {
    precision: prec,
    source: (raw.source || 'web_gps').trim() || 'web_gps',
  };

  if (raw.label) {
    out.label = raw.label.trim();
  }

  if (raw.captured_at) {
    out.captured_at = raw.captured_at.trim();
  }

  return applyQuantizedCoords(out, raw, prec) ? out : null;
}

/**
 * Build the client context payload attached to outgoing assistant messages.
 */
export function buildClientContextPayload({
  optIn = false,
  cached = null,
  precision = 'coarse',
  timezone = '',
}: {
  optIn?: boolean;
  cached?: RawClientLocation | null;
  precision?: string;
  timezone?: string;
} = {}) {
  const tz = timezone.trim();
  const payload: ClientContextPayload = {};

  if (tz) {
    payload.timezone = tz;
  }

  if (optIn && cached) {
    const loc = quantizeClientLocation(cached, precision);

    if (loc) {
      if (tz && !loc.timezone) {
        loc.timezone = tz;
      }

      payload.location = loc;
    }
  }

  return Object.keys(payload).length > 0 ? payload : null;
}

/**
 * Format a concise city/neighborhood label for the location chip.
 */
export function shortLocationLabel(label: string | null | undefined) {
  const clean = (label || '').trim();

  if (!clean) {
    return '';
  }

  const first = clean.split(',')[0].trim();

  if (first.length <= 18) {
    return first;
  }

  return `${first.slice(0, 17)}…`;
}

/**
 * Derive location button text, active state, and tooltip from client/server state.
 */
export function formatLocationButtonState({
  optIn = false,
  cached = null,
  serverResolved = null,
  supported = true,
}: {
  optIn?: boolean;
  cached?: RawClientLocation | null;
  serverResolved?: ServerLocationResolved | null;
  supported?: boolean;
} = {}) {
  if (!optIn) {
    const hasManualServer = Boolean(
      serverResolved?.available &&
        (serverResolved.status === 'live' || serverResolved.status === 'cached') &&
        serverResolved.location?.label
    );

    if (hasManualServer && serverResolved?.location?.label) {
      return {
        active: false,
        text: `📍 ${shortLocationLabel(serverResolved.location.label)}`,
        title: `Server cached location: ${serverResolved.location.label} (browser sharing off — tap to manage)`,
      } satisfies LocationButtonState;
    }

    return {
      active: false,
      text: '📍',
      title: supported
        ? 'Location sharing is off (tap to opt in with coarse ~1 km location)'
        : 'Location sharing is off (HTTPS required for GPS; tap to set city manually)',
    } satisfies LocationButtonState;
  }

  const label = cached?.label || serverResolved?.location?.label || '';
  const short = shortLocationLabel(label);

  return {
    active: true,
    text: short ? `📍 ${short}` : '📍 On',
    title: label
      ? `Sharing approximate location: ${label} (tap to refresh or disable)`
      : 'Location sharing enabled (tap to refresh or disable)',
  } satisfies LocationButtonState;
}
