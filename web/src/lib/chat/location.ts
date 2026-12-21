import { api } from '../api';
import {
  getStringProp,
  isNumber,
  type JsonValue,
  parseJsonObject,
  readErrorMessage,
  toJsonValue,
} from '../decode';

const LOCATION_URL = '/v1/assistant/location';
const OPT_IN_KEY = 'fleet_chat_location_opt_in';
const CACHE_KEY = 'fleet_chat_location_cache';
const CACHE_MAX_AGE_MS = 10 * 60 * 1000;

export type LocationPrecision = 'coarse' | 'exact';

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

export interface ChatLocationState {
  optIn: boolean;
  precision: LocationPrecision;
  supported: boolean;
  cached: ClientLocation | null;
  serverResolved: ServerLocationResolved | null;
  button: { active: boolean; text: string; title: string };
  cityLabel: string;
  timezone: string;
}

export interface ChatLocationControllerOptions {
  initialPrecision?: string;
  signal?: AbortSignal | null;
  sendMessage?: (prompt: string) => Promise<void> | void;
  onStateChange?: (state: ChatLocationState) => void;
  onToast?: (message: string, kind: 'ok' | 'warn' | 'error' | 'info') => void;
  onOpenModal?: (mode: 'opt-in' | 'active', followUpPrompt: string) => void;
}

export type ChatLocationController = ReturnType<typeof createChatLocationController>;

type ResolvedEnvelope = { resolved?: ServerLocationResolved } | null;

type GpsResult = { ok: true; loc: ClientLocation | null } | { ok: false; message: string };

const GPS_MODES = {
  enable: [300_000, true, 'Location permission declined or unavailable', 'Location enabled'],
  refresh: [0, false, 'Could not refresh location', 'Location refreshed'],
} as const;

const normPrecision = (p?: string | null) =>
  ((p || '').toLowerCase() === 'exact' ? 'exact' : 'coarse') satisfies LocationPrecision;

const safeTry = <T>(fn: () => T, fallback: T) => {
  try {
    return fn();
  } catch {
    return fallback;
  }
};

const browserTimezone = () =>
  safeTry(() => Intl.DateTimeFormat().resolvedOptions().timeZone || '', '');

const isGeoSupported = () =>
  safeTry(
    () =>
      'window' in globalThis &&
      window.isSecureContext &&
      'geolocation' in window.navigator &&
      'getCurrentPosition' in window.navigator.geolocation,
    false
  );

const roundCoord = (val: number | string | null | undefined, factor: number) => {
  const num = val === null || val === undefined || val === '' ? Number.NaN : Number(val);

  return Number.isFinite(num) ? Math.round(num * factor) / factor : null;
};

function quantizeLocation(raw: RawClientLocation | null | undefined, precision = 'coarse') {
  if (!raw) {
    return null;
  }

  const prec = normPrecision(precision);
  const factor = prec === 'exact' ? 10_000 : 100;
  const qLat = roundCoord(raw.lat, factor);
  const qLng = roundCoord(raw.lng, factor);

  const out: ClientLocation = {
    precision: prec,
    source: (raw.source || 'web_gps').trim() || 'web_gps',
    label: raw.label?.trim() || undefined,
    captured_at: raw.captured_at?.trim() || undefined,
  };

  if (qLat !== null && qLng !== null && Math.abs(qLat) <= 90 && Math.abs(qLng) <= 180) {
    const acc = Number(raw.accuracy_m);
    const validAcc = Number.isFinite(acc) && acc > 0 ? Math.round(acc) : 0;
    out.lat = qLat;
    out.lng = qLng;
    out.accuracy_m = prec === 'coarse' ? Math.max(1100, validAcc) : validAcc || undefined;

    return out;
  }

  return out.label ? out : null;
}

export function buildClientContextPayload(
  opts: {
    optIn?: boolean;
    cached?: RawClientLocation | null;
    precision?: string;
    timezone?: string;
  } = {}
) {
  const tz = (opts.timezone || '').trim();
  const payload: { timezone?: string; location?: ClientLocation } = tz ? { timezone: tz } : {};
  const loc = opts.optIn && opts.cached ? quantizeLocation(opts.cached, opts.precision) : null;

  if (loc) {
    loc.timezone = loc.timezone || tz || undefined;
    payload.location = loc;
  }

  return Object.keys(payload).length > 0 ? payload : null;
}

export const loadLocationOptIn = () =>
  safeTry(() => 'localStorage' in globalThis && localStorage.getItem(OPT_IN_KEY) === '1', false);

const setStorage = (key: string, val: string | null) =>
  safeTry(() => {
    if (!('localStorage' in globalThis)) {
      return;
    }

    if (val === null) {
      localStorage.removeItem(key);
    } else {
      localStorage.setItem(key, val);
    }
  }, undefined);

const numOrUndef = (v: JsonValue | undefined) => (isNumber(v) ? v : undefined);

function readCachedLocation(maxAgeMs = CACHE_MAX_AGE_MS) {
  return safeTry(() => {
    const raw = 'localStorage' in globalThis ? localStorage.getItem(CACHE_KEY) : null;
    const obj = raw ? parseJsonObject(raw) : null;

    if (!obj) {
      return null;
    }

    const saved = numOrUndef(obj.saved_at_ms);

    if (maxAgeMs > 0 && saved && Date.now() - saved > maxAgeMs) {
      return null;
    }

    return {
      precision: normPrecision(getStringProp(obj, 'precision', 'coarse')),
      source: getStringProp(obj, 'source', 'web_gps') || 'web_gps',
      label: getStringProp(obj, 'label') || undefined,
      captured_at: getStringProp(obj, 'captured_at') || undefined,
      timezone: getStringProp(obj, 'timezone') || undefined,
      lat: numOrUndef(obj.lat),
      lng: numOrUndef(obj.lng),
      accuracy_m: numOrUndef(obj.accuracy_m),
      saved_at_ms: saved,
    } satisfies ClientLocation;
  }, null);
}

const saveCached = (loc: Partial<ClientLocation> | null) =>
  setStorage(CACHE_KEY, loc ? JSON.stringify({ ...loc, saved_at_ms: Date.now() }) : null);

function formatButton(
  optIn: boolean,
  cached: RawClientLocation | null,
  srv: ServerLocationResolved | null,
  supported: boolean
) {
  const short = (s?: string | null) => {
    const first = (s || '').trim().split(',')[0].trim();

    return first.length <= 18 ? first : `${first.slice(0, 17)}…`;
  };

  if (!optIn) {
    const srvLabel = srv?.location?.label;

    if (srv?.available && (srv.status === 'live' || srv.status === 'cached') && srvLabel) {
      return {
        active: false,
        text: `📍 ${short(srvLabel)}`,
        title: `Server cached location: ${srvLabel} (browser sharing off — tap to manage)`,
      };
    }

    const hint = supported
      ? 'tap to opt in with coarse ~1 km location'
      : 'HTTPS required for GPS; tap to set city manually';

    return { active: false, text: '📍', title: `Location sharing is off (${hint})` };
  }

  const label = cached?.label || srv?.location?.label || '';
  const chip = short(label);

  return {
    active: true,
    text: chip ? `📍 ${chip}` : '📍 On',
    title: label
      ? `Sharing approximate location: ${label} (tap to refresh or disable)`
      : 'Location sharing enabled (tap to refresh or disable)',
  };
}

function requestGPS(options: PositionOptions, prec: LocationPrecision, raceTimeoutMs = 0) {
  if (!isGeoSupported()) {
    return Promise.resolve({ ok: false, message: 'unsupported' } satisfies GpsResult);
  }

  return new Promise<GpsResult>((resolve) => {
    let settled = false;

    const done = (res: GpsResult) => {
      if (timer) {
        clearTimeout(timer);
      }

      if (!settled) {
        settled = true;
        resolve(res);
      }
    };

    const timer =
      raceTimeoutMs > 0
        ? setTimeout(() => done({ ok: false, message: 'timeout' }), raceTimeoutMs)
        : null;

    window.navigator.geolocation.getCurrentPosition(
      ({ coords }) =>
        done({
          ok: true,
          loc: quantizeLocation(
            {
              lat: coords.latitude,
              lng: coords.longitude,
              accuracy_m: coords.accuracy,
              source: 'web_gps',
              captured_at: new Date().toISOString(),
            },
            prec
          ),
        }),
      (err) => done({ ok: false, message: err.message || '' }),
      options
    );
  });
}

export function createChatLocationController(opts: ChatLocationControllerOptions = {}) {
  let precision: LocationPrecision = normPrecision(opts.initialPrecision);
  let serverResolved: ServerLocationResolved | null = null;

  const getState = () => {
    const optIn = loadLocationOptIn();
    const cached = readCachedLocation(0);
    const supported = isGeoSupported();
    const button = formatButton(optIn, cached, serverResolved, supported);

    return {
      optIn,
      precision,
      supported,
      cached,
      serverResolved,
      button,
      cityLabel: button.text.replace(/^📍\s*/, '').trim(),
      timezone: browserTimezone() || serverResolved?.timezone || 'UTC',
    } satisfies ChatLocationState;
  };

  const applyServer = (data: ServerLocationResolved | null | undefined) => {
    serverResolved = data || null;

    if (serverResolved?.precision) {
      precision = normPrecision(serverResolved.precision);
    }

    opts.onStateChange?.(getState());
  };

  const syncToServer = async (loc: Partial<ClientLocation>) => {
    try {
      const body = toJsonValue({
        ...loc,
        timezone: loc.timezone || browserTimezone(),
        source: loc.source || 'web_gps',
      });

      const resolved = (await api<ResolvedEnvelope>('POST', LOCATION_URL, body))?.resolved || null;

      if (resolved) {
        if (resolved.location?.label) {
          saveCached({ ...(readCachedLocation(0) || loc), ...resolved.location });
        }

        applyServer(resolved);
      }

      return resolved;
    } catch (err) {
      opts.onToast?.(readErrorMessage(err, 'Failed to sync location'), 'error');

      return null;
    }
  };

  const announce = async (prefix: string, label: string, followUp: string) => {
    opts.onToast?.(`${prefix}: ${label}`, 'ok');

    if (followUp && opts.sendMessage) {
      await opts.sendMessage(followUp);
    }
  };

  const captureGPS = async (mode: keyof typeof GPS_MODES, followUp = '') => {
    const [maxAge, enable, fail, ok] = GPS_MODES[mode];

    const geo = await requestGPS(
      { enableHighAccuracy: false, maximumAge: maxAge, timeout: 8000 },
      precision
    );

    if (!geo.ok) {
      opts.onToast?.(`${fail} (${geo.message || 'denied'})`, 'warn');

      return null;
    }

    if (enable) {
      setStorage(OPT_IN_KEY, '1');
    }

    if (geo.loc) {
      saveCached(geo.loc);
      const resolved = await syncToServer(geo.loc);
      opts.onStateChange?.(getState());
      await announce(ok, resolved?.location?.label || `${geo.loc.lat}, ${geo.loc.lng}`, followUp);
    }

    return geo.loc;
  };

  opts.onStateChange?.(getState());

  return {
    getState,
    browserTimezone,
    getServerResolved: () => serverResolved,
    handleLocationUpdated: applyServer,
    openLocationModal: (followUp = '') =>
      opts.onOpenModal?.(loadLocationOptIn() ? 'active' : 'opt-in', followUp),
    enableGPSLocation: (followUp = '') => captureGPS('enable', followUp),
    refreshLocation: () => captureGPS('refresh'),
    fetchLocationStatus: async () => {
      try {
        const res = await api<ServerLocationResolved | null>(
          'GET',
          LOCATION_URL,
          undefined,
          opts.signal ? { signal: opts.signal } : {}
        );

        if (!opts.signal?.aborted) {
          applyServer(res);
        }
      } catch {
        return;
      }
    },
    acquireQuickLocationForSend: async () => {
      if (!loadLocationOptIn()) {
        return null;
      }

      const fresh = readCachedLocation();

      if (fresh && (fresh.lat !== undefined || fresh.label)) {
        return fresh;
      }

      const geo = await requestGPS(
        { enableHighAccuracy: false, maximumAge: 300_000, timeout: 5000 },
        precision,
        1500
      );

      if (geo.ok && geo.loc) {
        saveCached(geo.loc);
        opts.onStateChange?.(getState());
        void syncToServer(geo.loc);

        return geo.loc;
      }

      return readCachedLocation(0);
    },
    setManualLocation: async (label: string, followUp = '') => {
      const clean = label.trim();

      if (!clean) {
        opts.onToast?.('Enter a city or neighborhood first', 'warn');

        return null;
      }

      const res = await syncToServer({
        label: clean,
        source: 'web_manual',
        timezone: browserTimezone(),
      });

      if (res) {
        await announce('Location set', clean, followUp);
      }

      return res;
    },
    disableAndClearLocation: async () => {
      setStorage(OPT_IN_KEY, null);
      saveCached(null);

      try {
        applyServer((await api<ResolvedEnvelope>('DELETE', LOCATION_URL))?.resolved);
      } catch {
        applyServer(null);
      }

      opts.onToast?.('Location sharing disabled & cleared', 'info');
    },
  };
}
