import {
  buildClientContextPayload,
  type ChatLocationController,
  type ChatLocationControllerOptions,
  type ChatLocationState,
  type ClientContextPayload,
  type ClientLocation,
  DEFAULT_LOCATION_CACHE_MAX_AGE_MS,
  defaultStorage,
  defaultWindow,
  formatLocationButtonState,
  type GeolocationErrorLike,
  type GeolocationPositionLike,
  type GeolocationWindowLike,
  hasGeolocationApi,
  isGeolocationAvailable,
  LOCATION_CACHE_KEY,
  LOCATION_OPT_IN_KEY,
  type LocationApiFn,
  type LocationButtonState,
  type LocationPrecision,
  type LocationToastKind,
  normalizePrecision,
  quantizeClientLocation,
  type RawClientLocation,
  roundCoord,
  type ServerLocationResolved,
  type StorageLike,
  shortLocationLabel,
} from './locationFormat';
import {
  acquirePositionWithTimeout,
  clearCachedLocation,
  defaultLocationApi,
  loadCachedLocation,
  loadLocationOptIn,
  quantizeGeoPosition,
  requestGeolocation,
  saveCachedLocation,
  saveLocationOptIn,
} from './locationStorage';

export {
  buildClientContextPayload,
  type ChatLocationController,
  type ChatLocationControllerOptions,
  type ChatLocationState,
  type ClientContextPayload,
  type ClientLocation,
  clearCachedLocation,
  DEFAULT_LOCATION_CACHE_MAX_AGE_MS,
  formatLocationButtonState,
  type GeolocationErrorLike,
  type GeolocationPositionLike,
  type GeolocationWindowLike,
  isGeolocationAvailable,
  LOCATION_CACHE_KEY,
  LOCATION_OPT_IN_KEY,
  type LocationApiFn,
  type LocationButtonState,
  type LocationPrecision,
  type LocationToastKind,
  loadCachedLocation,
  loadLocationOptIn,
  quantizeClientLocation,
  type RawClientLocation,
  roundCoord,
  type ServerLocationResolved,
  type StorageLike,
  saveCachedLocation,
  saveLocationOptIn,
  shortLocationLabel,
};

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
  apiFn = defaultLocationApi,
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
