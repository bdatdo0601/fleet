import {
  getStringProp,
  isNumber,
  type JsonObject,
  type JsonValue,
  parseJsonObject,
  parseJsonValue,
  readJsonObject,
} from '../decode';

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

class LocationHttpError extends Error {
  status: number;
  data: JsonObject | null;

  constructor(message: string, status: number, data: JsonObject | null) {
    super(message);
    this.name = 'LocationHttpError';
    this.status = status;
    this.data = data;
  }
}

async function defaultApi<T = JsonObject>(
  method: string,
  path: string,
  body?: JsonValue | Partial<ClientLocation>,
  opts: { signal?: AbortSignal | null } = {}
) {
  const headers: { [key: string]: string } = {};

  const fetchOpts: RequestInit = {
    method,
    headers,
    credentials: 'same-origin',
  };

  if (opts.signal) {
    fetchOpts.signal = opts.signal;
  }

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    fetchOpts.body = JSON.stringify(body);
  }

  const resp = await fetch(path, fetchOpts);
  const text = await resp.text();
  let data: JsonObject | null = null;

  if (text) {
    try {
      const parsed = parseJsonValue(text);
      data = readJsonObject(parsed);
    } catch {
      data = null;
    }
  }

  if (!resp.ok) {
    const errField = getStringProp(data, 'error');
    const reasonField = getStringProp(data, 'reason');

    const msg =
      errField && reasonField
        ? `${errField}: ${reasonField}`
        : reasonField || errField || `${resp.status} ${resp.statusText}`;

    throw new LocationHttpError(msg, resp.status, data);
  }

  // WARNING: JSON payload shape is governed by the backend endpoint contract for T.
  return data as T;
}

function defaultStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

function defaultWindow() {
  return typeof window !== 'undefined' ? window : null;
}

function normalizePrecision(precision: string | null | undefined) {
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

type GeolocationCapableWindow = GeolocationWindowLike & {
  navigator: {
    geolocation: NonNullable<NonNullable<GeolocationWindowLike['navigator']>['geolocation']>;
  };
};

function hasGeolocationApi(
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
 * Read the persisted location opt-in flag from storage.
 */
export function loadLocationOptIn(storage: Pick<StorageLike, 'getItem'> | null = defaultStorage()) {
  if (!storage) {
    return false;
  }

  try {
    return storage.getItem(LOCATION_OPT_IN_KEY) === '1';
  } catch {
    return false;
  }
}

/**
 * Persist or clear the location opt-in flag in storage.
 */
export function saveLocationOptIn(
  storage: Pick<StorageLike, 'setItem' | 'removeItem'> | null = defaultStorage(),
  enabled = false
) {
  if (!storage) {
    return;
  }

  try {
    if (enabled) {
      storage.setItem(LOCATION_OPT_IN_KEY, '1');
    } else {
      storage.removeItem(LOCATION_OPT_IN_KEY);
    }
  } catch {
    return;
  }
}

function decodeCachedLocation(obj: JsonObject) {
  const out: ClientLocation = {
    precision: normalizePrecision(getStringProp(obj, 'precision', 'coarse')),
    source: getStringProp(obj, 'source', 'web_gps') || 'web_gps',
  };

  const label = getStringProp(obj, 'label');

  if (label) {
    out.label = label;
  }

  const capturedAt = getStringProp(obj, 'captured_at');

  if (capturedAt) {
    out.captured_at = capturedAt;
  }

  if (isNumber(obj.lat)) {
    out.lat = obj.lat;
  }

  if (isNumber(obj.lng)) {
    out.lng = obj.lng;
  }

  if (isNumber(obj.accuracy_m)) {
    out.accuracy_m = obj.accuracy_m;
  }

  const timezone = getStringProp(obj, 'timezone');

  if (timezone) {
    out.timezone = timezone;
  }

  if (isNumber(obj.saved_at_ms)) {
    out.saved_at_ms = obj.saved_at_ms;
  }

  return out;
}

/**
 * Load cached location from storage if present and within maxAgeMs.
 */
export function loadCachedLocation(
  storage: Pick<StorageLike, 'getItem'> | null = defaultStorage(),
  nowMs = Date.now(),
  maxAgeMs = DEFAULT_LOCATION_CACHE_MAX_AGE_MS
) {
  if (!storage) {
    return null;
  }

  try {
    const raw = storage.getItem(LOCATION_CACHE_KEY);

    if (!raw) {
      return null;
    }

    const parsed = parseJsonObject(raw);

    if (!parsed) {
      return null;
    }

    const loc = decodeCachedLocation(parsed);
    const savedAt = loc.saved_at_ms || 0;

    if (maxAgeMs > 0 && savedAt > 0 && nowMs - savedAt > maxAgeMs) {
      return null;
    }

    return loc;
  } catch {
    return null;
  }
}

/**
 * Save a client location snapshot into storage with a timestamp.
 */
export function saveCachedLocation(
  storage: Pick<StorageLike, 'setItem'> | null = defaultStorage(),
  loc: Partial<ClientLocation> | null = null,
  nowMs = Date.now()
) {
  if (!(storage && loc)) {
    return;
  }

  try {
    storage.setItem(
      LOCATION_CACHE_KEY,
      JSON.stringify({
        ...loc,
        saved_at_ms: nowMs,
      })
    );
  } catch {
    return;
  }
}

/**
 * Remove any cached client location from storage.
 */
export function clearCachedLocation(
  storage: Pick<StorageLike, 'removeItem'> | null = defaultStorage()
) {
  if (!storage) {
    return;
  }

  try {
    storage.removeItem(LOCATION_CACHE_KEY);
  } catch {
    return;
  }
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

type GeolocationResult =
  | { ok: true; pos: GeolocationPositionLike }
  | { ok: false; message: string };

function requestGeolocation(
  curWin: GeolocationWindowLike | null,
  options: { enableHighAccuracy?: boolean; maximumAge?: number; timeout?: number }
) {
  return new Promise<GeolocationResult>((resolve) => {
    if (!hasGeolocationApi(curWin)) {
      resolve({ ok: false, message: 'unsupported' });

      return;
    }

    curWin.navigator.geolocation.getCurrentPosition(
      (pos) => resolve({ ok: true, pos }),
      (geoErr) => resolve({ ok: false, message: geoErr.message || '' }),
      options
    );
  });
}

function quantizeGeoPosition(pos: GeolocationPositionLike, precision: LocationPrecision) {
  return quantizeClientLocation(
    {
      lat: pos.coords.latitude,
      lng: pos.coords.longitude,
      accuracy_m: pos.coords.accuracy,
      source: 'web_gps',
      captured_at: new Date().toISOString(),
    },
    precision
  );
}

function acquirePositionWithTimeout(
  curWin: GeolocationWindowLike | null,
  store: StorageLike | null,
  locationPrecision: LocationPrecision,
  onQuantized: (q: ClientLocation) => void
) {
  return new Promise<ClientLocation | null>((resolve) => {
    if (!hasGeolocationApi(curWin)) {
      resolve(loadCachedLocation(store, Date.now(), 0));

      return;
    }

    let settled = false;

    const done = (val: ClientLocation | null) => {
      if (!settled) {
        settled = true;
        resolve(val);
      }
    };

    const timer = setTimeout(() => {
      done(loadCachedLocation(store, Date.now(), 0));
    }, 1500);

    curWin.navigator.geolocation.getCurrentPosition(
      (pos) => {
        clearTimeout(timer);
        const q = quantizeGeoPosition(pos, locationPrecision);

        if (q) {
          onQuantized(q);
        }

        done(q);
      },
      () => {
        clearTimeout(timer);
        done(loadCachedLocation(store, Date.now(), 0));
      },
      { enableHighAccuracy: false, maximumAge: 300_000, timeout: 5000 }
    );
  });
}

/**
 * Controller for chat location state, server sync, and quick location acquisition on send.
 */
export function createChatLocationController({
  isEventsFeed = false,
  initialPrecision = 'coarse',
  signal = null,
  sendMessage,
  storage,
  win,
  apiFn = defaultApi,
  onStateChange,
  onToast,
  onOpenModal,
}: ChatLocationControllerOptions = {}) {
  let locationPrecision: LocationPrecision = normalizePrecision(initialPrecision);
  let serverLocationResolved: ServerLocationResolved | null = null;

  const getStorage = () => (storage === undefined ? defaultStorage() : storage);
  const getWindow = () => (win === undefined ? defaultWindow() : win);

  const notifyToast = (message: string, kind: LocationToastKind) => {
    onToast?.(message, kind);
  };

  const browserTimezone = () => {
    try {
      return Intl.DateTimeFormat().resolvedOptions().timeZone || '';
    } catch {
      return '';
    }
  };

  const computeState = () => {
    const store = getStorage();
    const optIn = loadLocationOptIn(store);
    const cached = loadCachedLocation(store, Date.now(), 0);
    const supported = isGeolocationAvailable(getWindow());

    const button = formatLocationButtonState({
      optIn,
      cached,
      serverResolved: serverLocationResolved,
      supported,
    });

    const cityLabel = button.text.replace(/^📍\s*/, '').trim();

    return {
      optIn,
      precision: locationPrecision,
      supported,
      cached,
      serverResolved: serverLocationResolved,
      button,
      cityLabel,
      timezone: browserTimezone() || serverLocationResolved?.timezone || 'UTC',
    } satisfies ChatLocationState;
  };

  const syncLocationButton = () => {
    const state = computeState();
    onStateChange?.(state);

    return state.button;
  };

  const fetchLocationStatus = async () => {
    if (isEventsFeed) {
      return;
    }

    try {
      const res = await apiFn<ServerLocationResolved | null>(
        'GET',
        '/v1/assistant/location',
        undefined,
        { signal }
      );

      if (signal?.aborted) {
        return;
      }

      serverLocationResolved = res || null;

      if (res?.precision) {
        locationPrecision = normalizePrecision(res.precision);
      }

      syncLocationButton();
    } catch {
      return;
    }
  };

  const syncLocationToServer = async (loc: Partial<ClientLocation>) => {
    try {
      const res = await apiFn<{ resolved?: ServerLocationResolved } | null>(
        'POST',
        '/v1/assistant/location',
        {
          ...loc,
          timezone: loc.timezone || browserTimezone(),
          source: loc.source || 'web_gps',
        }
      );

      if (res?.resolved) {
        serverLocationResolved = res.resolved;

        if (res.resolved.location?.label) {
          const store = getStorage();
          const prev = loadCachedLocation(store, Date.now(), 0) || loc;
          saveCachedLocation(store, { ...prev, ...res.resolved.location });
        }

        syncLocationButton();
      }

      return res?.resolved || null;
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Failed to sync location';
      notifyToast(msg, 'error');

      return null;
    }
  };

  const acquireQuickLocationForSend = async () => {
    const store = getStorage();
    const curWin = getWindow();

    if (!loadLocationOptIn(store)) {
      return null;
    }

    const fresh = loadCachedLocation(store);

    if (fresh && (fresh.lat !== undefined || fresh.label)) {
      return fresh;
    }

    if (!hasGeolocationApi(curWin)) {
      return loadCachedLocation(store, Date.now(), 0);
    }

    return await acquirePositionWithTimeout(curWin, store, locationPrecision, (q) => {
      saveCachedLocation(store, q);
      syncLocationButton();
      void syncLocationToServer(q);
    });
  };

  const enableGPSLocation = async (followUpPrompt = '') => {
    const store = getStorage();
    const curWin = getWindow();

    if (!hasGeolocationApi(curWin)) {
      notifyToast('Location permission declined or unavailable (unsupported)', 'warn');

      return null;
    }

    const geo = await requestGeolocation(curWin, {
      enableHighAccuracy: false,
      maximumAge: 300_000,
      timeout: 8000,
    });

    if (!geo.ok) {
      notifyToast(
        `Location permission declined or unavailable (${geo.message || 'denied'})`,
        'warn'
      );

      return null;
    }

    saveLocationOptIn(store, true);
    const q = quantizeGeoPosition(geo.pos, locationPrecision);

    if (q) {
      saveCachedLocation(store, q);
      const resolved = await syncLocationToServer(q);
      syncLocationButton();

      const lbl = resolved?.location?.label || `${q.lat}, ${q.lng}`;
      notifyToast(`Location enabled: ${lbl}`, 'ok');

      if (followUpPrompt && sendMessage) {
        await sendMessage(followUpPrompt);
      }
    }

    return q;
  };

  const setManualLocation = async (label: string, followUpPrompt = '') => {
    const cleanLabel = label.trim();

    if (!cleanLabel) {
      notifyToast('Enter a city or neighborhood first', 'warn');

      return null;
    }

    const res = await syncLocationToServer({
      label: cleanLabel,
      source: 'web_manual',
      timezone: browserTimezone(),
    });

    if (res) {
      notifyToast(`Location set: ${cleanLabel}`, 'ok');

      if (followUpPrompt && sendMessage) {
        await sendMessage(followUpPrompt);
      }
    }

    return res;
  };

  const refreshLocation = async () => {
    const store = getStorage();
    const curWin = getWindow();

    if (!hasGeolocationApi(curWin)) {
      notifyToast('Could not refresh location (unsupported)', 'warn');

      return null;
    }

    const geo = await requestGeolocation(curWin, {
      enableHighAccuracy: false,
      maximumAge: 0,
      timeout: 8000,
    });

    if (!geo.ok) {
      notifyToast(`Could not refresh location (${geo.message || 'error'})`, 'warn');

      return null;
    }

    const q = quantizeGeoPosition(geo.pos, locationPrecision);

    if (q) {
      saveCachedLocation(store, q);
      const resolved = await syncLocationToServer(q);
      syncLocationButton();

      const lbl = resolved?.location?.label || `${q.lat}, ${q.lng}`;
      notifyToast(`Location refreshed: ${lbl}`, 'ok');
    }

    return q;
  };

  const disableAndClearLocation = async () => {
    const store = getStorage();
    saveLocationOptIn(store, false);
    clearCachedLocation(store);

    try {
      const res = await apiFn<{ resolved?: ServerLocationResolved } | null>(
        'DELETE',
        '/v1/assistant/location'
      );

      serverLocationResolved = res?.resolved || null;
    } catch {
      serverLocationResolved = null;
    }

    syncLocationButton();
    notifyToast('Location sharing disabled & cleared', 'info');
  };

  const openLocationModal = (followUpPrompt = '') => {
    const optIn = loadLocationOptIn(getStorage());
    onOpenModal?.(optIn ? 'active' : 'opt-in', followUpPrompt);
  };

  syncLocationButton();

  return {
    getState: computeState,
    syncLocationButton,
    fetchLocationStatus,
    syncLocationToServer,
    acquireQuickLocationForSend,
    enableGPSLocation,
    setManualLocation,
    refreshLocation,
    disableAndClearLocation,
    openLocationModal,
    handleLocationUpdated: (data) => {
      serverLocationResolved = data || null;

      if (serverLocationResolved?.precision) {
        locationPrecision = normalizePrecision(serverLocationResolved.precision);
      }

      syncLocationButton();
    },
    getPrecision: () => locationPrecision,
    getServerResolved: () => serverLocationResolved,
    browserTimezone,
  } satisfies ChatLocationController;
}
