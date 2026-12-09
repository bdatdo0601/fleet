import {
  getStringProp,
  isNumber,
  type JsonObject,
  type JsonValue,
  parseJsonObject,
  parseJsonValue,
  readJsonObject,
} from '../decode';
import {
  type ClientLocation,
  DEFAULT_LOCATION_CACHE_MAX_AGE_MS,
  defaultStorage,
  type GeolocationPositionLike,
  type GeolocationWindowLike,
  hasGeolocationApi,
  LOCATION_CACHE_KEY,
  LOCATION_OPT_IN_KEY,
  type LocationPrecision,
  normalizePrecision,
  quantizeClientLocation,
  type StorageLike,
} from './locationFormat';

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

export async function defaultLocationApi<T = JsonObject>(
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

  // WARNING: JSON payload layout is governed by the backend endpoint contract for T.
  return data as T;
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

type GeolocationResult =
  | { ok: true; pos: GeolocationPositionLike }
  | { ok: false; message: string };

export function requestGeolocation(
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

export function quantizeGeoPosition(pos: GeolocationPositionLike, precision: LocationPrecision) {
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

export function acquirePositionWithTimeout(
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
