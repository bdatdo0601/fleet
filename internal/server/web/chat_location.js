import { api, closeModal, el, field, openModal, toast } from "./lib.js";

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

/**
 * Controller for chat location button, opt-in/status modal, and quick location acquisition on send.
 */
export function createChatLocationController({ isEventsFeed, initialPrecision = "coarse", signal = null, sendMessage }) {
  let locationPrecision = initialPrecision || "coarse";
  let serverLocationResolved = null;

  const locBtnIcon = el("span", { className: "loc-btn-icon", text: "📍" });
  const locBtnLabel = el("span", { className: "loc-btn-label hidden" });
  const locBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm chat-composer-icon-btn loc-btn",
      disabled: isEventsFeed,
      title: "Location sharing",
      "aria-label": "Location sharing",
    },
    locBtnIcon,
    locBtnLabel,
  );

  const browserTimezone = () => {
    try {
      return (Intl && Intl.DateTimeFormat && Intl.DateTimeFormat().resolvedOptions().timeZone) || "";
    } catch {
      return "";
    }
  };

  const syncLocationButton = () => {
    const optIn = loadLocationOptIn();
    const cached = loadCachedLocation(undefined, Date.now(), 0);
    const ui = formatLocationButtonState({
      optIn,
      cached,
      serverResolved: serverLocationResolved,
      supported: isGeolocationAvailable(window),
    });
    const cityLabel = ui.text.replace(/^📍\s*/, "").trim();
    locBtnLabel.textContent = cityLabel;
    locBtnLabel.classList.toggle("hidden", !cityLabel);
    locBtn.title = ui.title;
    locBtn.classList.toggle("loc-btn-active", ui.active);
    locBtn.setAttribute("aria-pressed", ui.active ? "true" : "false");
  };

  const fetchLocationStatus = async () => {
    if (isEventsFeed) {
      return;
    }
    try {
      const res = await api("GET", "/v1/assistant/location", undefined, { signal });
      if (signal && signal.aborted) {
        return;
      }
      serverLocationResolved = res || null;
      if (res && res.precision) {
        locationPrecision = res.precision;
      }
      syncLocationButton();
    } catch {
      // keep existing UI state on transient offline errors
    }
  };

  const syncLocationToServer = async (loc) => {
    try {
      const res = await api("POST", "/v1/assistant/location", {
        ...loc,
        timezone: loc.timezone || browserTimezone(),
        source: loc.source || "web_gps",
      });
      if (res && res.resolved) {
        serverLocationResolved = res.resolved;
        if (res.resolved.location && res.resolved.location.label) {
          const prev = loadCachedLocation(undefined, Date.now(), 0) || loc;
          saveCachedLocation(undefined, { ...prev, ...res.resolved.location });
        }
        syncLocationButton();
      }
      return res && res.resolved;
    } catch (err) {
      toast(err.message, "error");
      return null;
    }
  };

  const acquireQuickLocationForSend = async () => {
    if (!loadLocationOptIn()) {
      return null;
    }
    const fresh = loadCachedLocation();
    if (fresh && (fresh.lat !== undefined || fresh.label)) {
      return fresh;
    }
    if (!isGeolocationAvailable(window)) {
      return loadCachedLocation(undefined, Date.now(), 0);
    }
    return new Promise((resolve) => {
      let settled = false;
      const done = (val) => {
        if (!settled) {
          settled = true;
          resolve(val);
        }
      };
      const timer = setTimeout(() => {
        done(loadCachedLocation(undefined, Date.now(), 0));
      }, 1500);
      window.navigator.geolocation.getCurrentPosition(
        (pos) => {
          clearTimeout(timer);
          const q = quantizeClientLocation(
            {
              lat: pos.coords.latitude,
              lng: pos.coords.longitude,
              accuracy_m: pos.coords.accuracy,
              source: "web_gps",
              captured_at: new Date().toISOString(),
            },
            locationPrecision,
          );
          if (q) {
            saveCachedLocation(undefined, q);
            syncLocationButton();
            void syncLocationToServer(q);
          }
          done(q);
        },
        () => {
          clearTimeout(timer);
          done(loadCachedLocation(undefined, Date.now(), 0));
        },
        { enableHighAccuracy: false, maximumAge: 300000, timeout: 5000 },
      );
    });
  };

  const openLocationModal = (followUpPrompt = "") => {
    const optIn = loadLocationOptIn();
    const supported = isGeolocationAvailable(window);
    const cached = loadCachedLocation(undefined, Date.now(), 0);
    const manualIn = el("input", {
      type: "text",
      placeholder: "e.g. Boston, MA",
      value: (serverLocationResolved && serverLocationResolved.location && serverLocationResolved.location.label) || "",
    });
    const saveManualLocation = async () => {
      const label = manualIn.value.trim();
      if (!label) {
        toast("Enter a city or neighborhood first", "warn");
        return;
      }
      const res = await syncLocationToServer({ label, source: "web_manual", timezone: browserTimezone() });
      if (res) {
        closeModal();
        toast(`Location set: ${label}`, "ok");
        if (followUpPrompt) {
          await sendMessage(followUpPrompt);
        }
      }
    };

    if (!optIn) {
      const precDesc = locationPrecision === "exact" ? "exact (~11 m)" : "coarse (~1 km, 2 decimals)";
      const body = el(
        "div",
        { className: "stack" },
        el("p", {
          className: "small m-0",
          text: `Share your ${precDesc} location with Fleet Assistant so maps, local search, and flight tools know where you are. Coordinates are quantized in the browser before upload, cached on the lighthouse for reverse geocoding to city/region, and never saved in chat history or Obsidian memory.`,
        }),
        !supported
          ? el("div", {
              className: "small muted",
              text: "Browser GPS requires an HTTPS origin (your Fleet tlsdns URL). You can still set a city or neighborhood manually below.",
            })
          : null,
        supported
          ? el(
              "div",
              { className: "actions-row" },
              el("button", {
                type: "button",
                className: "btn btn-primary",
                text: locationPrecision === "exact" ? "Enable Exact Location" : "Enable Approximate Location (~1 km)",
                onclick: () => {
                  const errNote = (msg) => toast(msg, "warn");
                  window.navigator.geolocation.getCurrentPosition(
                    async (pos) => {
                      saveLocationOptIn(undefined, true);
                      const q = quantizeClientLocation(
                        {
                          lat: pos.coords.latitude,
                          lng: pos.coords.longitude,
                          accuracy_m: pos.coords.accuracy,
                          source: "web_gps",
                          captured_at: new Date().toISOString(),
                        },
                        locationPrecision,
                      );
                      if (q) {
                        saveCachedLocation(undefined, q);
                        const resolved = await syncLocationToServer(q);
                        syncLocationButton();
                        closeModal();
                        const lbl = (resolved && resolved.location && resolved.location.label) || `${q.lat}, ${q.lng}`;
                        toast(`Location enabled: ${lbl}`, "ok");
                        if (followUpPrompt) {
                          await sendMessage(followUpPrompt);
                        }
                      }
                    },
                    (geoErr) => {
                      errNote(`Location permission declined or unavailable (${geoErr && geoErr.message ? geoErr.message : "denied"})`);
                    },
                    { enableHighAccuracy: false, maximumAge: 300000, timeout: 8000 },
                  );
                },
              }),
              el("button", { type: "button", className: "btn", text: "Not Now", onclick: closeModal }),
            )
          : null,
        el(
          "div",
          { className: "stack-sm" },
          field("Or set city / neighborhood manually", manualIn),
          el("div", { className: "actions-row" }, el("button", { type: "button", className: "btn btn-sm", text: "Set City Manually", onclick: () => void saveManualLocation() })),
        ),
      );
      openModal("Share Approximate Location?", body);
      return;
    }

    const activeLoc = (serverLocationResolved && serverLocationResolved.location) || cached || {};
    const coordText =
      activeLoc.lat !== undefined && activeLoc.lng !== undefined ? `${activeLoc.lat}, ${activeLoc.lng} (${activeLoc.precision || locationPrecision})` : "city label only";
    const statusBody = el(
      "div",
      { className: "stack" },
      el(
        "div",
        { className: "kv-list small" },
        el("div", { className: "kv-label", text: "Label" }),
        el("div", { className: "kv-value", text: activeLoc.label || "(resolving…)" }),
        el("div", { className: "kv-label", text: "Coordinates" }),
        el("div", { className: "kv-value mono", text: coordText }),
        el("div", { className: "kv-label", text: "Timezone" }),
        el("div", { className: "kv-value mono", text: browserTimezone() || (serverLocationResolved && serverLocationResolved.timezone) || "UTC" }),
      ),
      el(
        "div",
        { className: "actions-row" },
        supported
          ? el("button", {
              type: "button",
              className: "btn btn-primary",
              text: "Refresh Now",
              onclick: () => {
                window.navigator.geolocation.getCurrentPosition(
                  async (pos) => {
                    const q = quantizeClientLocation(
                      {
                        lat: pos.coords.latitude,
                        lng: pos.coords.longitude,
                        accuracy_m: pos.coords.accuracy,
                        source: "web_gps",
                        captured_at: new Date().toISOString(),
                      },
                      locationPrecision,
                    );
                    if (q) {
                      saveCachedLocation(undefined, q);
                      const resolved = await syncLocationToServer(q);
                      syncLocationButton();
                      closeModal();
                      const lbl = (resolved && resolved.location && resolved.location.label) || `${q.lat}, ${q.lng}`;
                      toast(`Location refreshed: ${lbl}`, "ok");
                    }
                  },
                  (geoErr) => {
                    toast(`Could not refresh location (${geoErr && geoErr.message ? geoErr.message : "error"})`, "warn");
                  },
                  { enableHighAccuracy: false, maximumAge: 0, timeout: 8000 },
                );
              },
            })
          : null,
        el("button", {
          type: "button",
          className: "btn btn-danger",
          text: "Disable & Clear",
          onclick: async () => {
            saveLocationOptIn(undefined, false);
            clearCachedLocation();
            try {
              const res = await api("DELETE", "/v1/assistant/location");
              serverLocationResolved = (res && res.resolved) || null;
            } catch {
              serverLocationResolved = null;
            }
            syncLocationButton();
            closeModal();
            toast("Location sharing disabled & cleared", "info");
          },
        }),
        el("button", { type: "button", className: "btn", text: "Close", onclick: closeModal }),
      ),
    );
    openModal("Location Sharing Active", statusBody);
  };

  locBtn.addEventListener("click", () => openLocationModal(""));
  syncLocationButton();

  return {
    locBtn,
    syncLocationButton,
    fetchLocationStatus,
    acquireQuickLocationForSend,
    openLocationModal,
    handleLocationUpdated: (data) => {
      serverLocationResolved = data || null;
      if (serverLocationResolved && serverLocationResolved.precision) {
        locationPrecision = serverLocationResolved.precision;
      }
      syncLocationButton();
    },
    getPrecision: () => locationPrecision,
    browserTimezone,
  };
}

