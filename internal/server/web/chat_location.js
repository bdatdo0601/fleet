export const LOCATION_OPT_IN_KEY = "fleet_chat_location_opt_in";
export const LOCATION_CACHE_KEY = "fleet_chat_location_cache";
export const DEFAULT_LOCATION_CACHE_MAX_AGE_MS = 10 * 60 * 1000;

function defaultStorage() {
  return typeof localStorage !== "undefined" ? localStorage : null;
}

export function roundCoord(val, precision = "coarse") {
  const num = Number(val);
  if (!Number.isFinite(num)) {
    return null;
  }
  const factor = String(precision || "").toLowerCase() === "exact" ? 10000 : 100;
  return Math.round(num * factor) / factor;
}

export function isGeolocationAvailable(win = typeof window !== "undefined" ? window : null) {
  if (!win) {
    return false;
  }
  if (win.isSecureContext === false) {
    return false;
  }
  return Boolean(win.navigator && win.navigator.geolocation && typeof win.navigator.geolocation.getCurrentPosition === "function");
}

export function quantizeClientLocation(raw, precision = "coarse") {
  if (!raw || typeof raw !== "object") {
    return null;
  }
  const prec = String(precision || "").toLowerCase() === "exact" ? "exact" : "coarse";
  const hasLat = raw.lat !== undefined && raw.lat !== null && raw.lat !== "";
  const hasLng = raw.lng !== undefined && raw.lng !== null && raw.lng !== "";
  const out = {
    precision: prec,
    source: String(raw.source || "web_gps").trim() || "web_gps",
  };
  if (raw.label) {
    out.label = String(raw.label).trim();
  }
  if (raw.captured_at) {
    out.captured_at = String(raw.captured_at).trim();
  }
  if (hasLat && hasLng) {
    const qLat = roundCoord(raw.lat, prec);
    const qLng = roundCoord(raw.lng, prec);
    if (qLat === null || qLng === null || qLat < -90 || qLat > 90 || qLng < -180 || qLng > 180) {
      return out.label ? out : null;
    }
    out.lat = qLat;
    out.lng = qLng;
    const rawAcc = Number(raw.accuracy_m);
    if (prec === "coarse") {
      out.accuracy_m = Number.isFinite(rawAcc) && rawAcc > 0 ? Math.max(1100, Math.round(rawAcc)) : 1100;
    } else if (Number.isFinite(rawAcc) && rawAcc > 0) {
      out.accuracy_m = Math.round(rawAcc);
    }
    return out;
  }
  return out.label ? out : null;
}

export function loadLocationOptIn(storage = defaultStorage()) {
  if (!storage) {
    return false;
  }
  try {
    return storage.getItem(LOCATION_OPT_IN_KEY) === "1";
  } catch {
    return false;
  }
}

export function saveLocationOptIn(storage = defaultStorage(), enabled = false) {
  if (!storage) {
    return;
  }
  try {
    if (enabled) {
      storage.setItem(LOCATION_OPT_IN_KEY, "1");
    } else {
      storage.removeItem(LOCATION_OPT_IN_KEY);
    }
  } catch {
    // ignore storage quota/privacy errors
  }
}

export function loadCachedLocation(storage = defaultStorage(), nowMs = Date.now(), maxAgeMs = DEFAULT_LOCATION_CACHE_MAX_AGE_MS) {
  if (!storage) {
    return null;
  }
  try {
    const raw = storage.getItem(LOCATION_CACHE_KEY);
    if (!raw) {
      return null;
    }
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object") {
      return null;
    }
    const savedAt = Number(parsed.saved_at_ms || 0);
    if (maxAgeMs > 0 && savedAt > 0 && nowMs - savedAt > maxAgeMs) {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

export function saveCachedLocation(storage = defaultStorage(), loc = null, nowMs = Date.now()) {
  if (!storage || !loc) {
    return;
  }
  try {
    storage.setItem(
      LOCATION_CACHE_KEY,
      JSON.stringify({
        ...loc,
        saved_at_ms: nowMs,
      }),
    );
  } catch {
    // ignore storage errors
  }
}

export function clearCachedLocation(storage = defaultStorage()) {
  if (!storage) {
    return;
  }
  try {
    storage.removeItem(LOCATION_CACHE_KEY);
  } catch {
    // ignore storage errors
  }
}

export function buildClientContextPayload({ optIn = false, cached = null, precision = "coarse", timezone = "" } = {}) {
  const tz = String(timezone || "").trim();
  const payload = {};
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

export function shortLocationLabel(label) {
  const clean = String(label || "").trim();
  if (!clean) {
    return "";
  }
  const first = clean.split(",")[0].trim();
  if (first.length <= 18) {
    return first;
  }
  return `${first.slice(0, 17)}…`;
}

export function formatLocationButtonState({ optIn = false, cached = null, serverResolved = null, supported = true } = {}) {
  if (!optIn) {
    const hasManualServer =
      serverResolved &&
      serverResolved.available &&
      (serverResolved.status === "live" || serverResolved.status === "cached") &&
      serverResolved.location &&
      serverResolved.location.label;
    if (hasManualServer) {
      return {
        active: false,
        text: `📍 ${shortLocationLabel(serverResolved.location.label)}`,
        title: `Server cached location: ${serverResolved.location.label} (browser sharing off — tap to manage)`,
      };
    }
    return {
      active: false,
      text: "📍",
      title: supported
        ? "Location sharing is off (tap to opt in with coarse ~1 km location)"
        : "Location sharing is off (HTTPS required for GPS; tap to set city manually)",
    };
  }
  const label =
    (cached && cached.label) ||
    (serverResolved && serverResolved.location && serverResolved.location.label) ||
    "";
  const short = shortLocationLabel(label);
  return {
    active: true,
    text: short ? `📍 ${short}` : "📍 On",
    title: label
      ? `Sharing approximate location: ${label} (tap to refresh or disable)`
      : "Location sharing enabled (tap to refresh or disable)",
  };
}
