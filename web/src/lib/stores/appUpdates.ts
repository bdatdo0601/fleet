import { hasPendingWrites } from '../api';
import { readErrorMessage } from '../decode';
import { restorePagePosition, saveReloadPosition } from './reloadPosition';

const checkInterval = 15 * 60_000;
const attemptedKey = 'fleet_reload_target';
const buildSelector = 'meta[name="fleet-build"]';

const CHUNK_ERROR_RE =
  /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|Unable to preload CSS|ChunkLoadError/i;

export function isChunkLoadError(message: string) {
  return CHUNK_ERROR_RE.test(message);
}

interface UpdateHost {
  editing: boolean;
  modalOpen: boolean;
  activeChatChannel: string;
  activeChatTopic: string;
  updateReady: boolean;
  refreshingApp: boolean;
  lastNonFatalError: string;
  handleOnline: (preserveForm?: boolean) => void;
  toast: (message: string, kind: 'warn') => void;
}

function buildID(doc: Document) {
  return doc.querySelector<HTMLMetaElement>(buildSelector)?.content || '';
}

async function probeBuild(signal: AbortSignal) {
  const response = await fetch('/', { cache: 'no-store', redirect: 'error', signal });

  if (
    !response.ok ||
    response.redirected ||
    !response.headers.get('content-type')?.includes('text/html')
  ) {
    throw new Error('Fleet returned an invalid app page');
  }

  const build = buildID(new DOMParser().parseFromString(await response.text(), 'text/html'));

  if (!build) {
    throw new Error('Fleet build information unavailable');
  }

  return build;
}

function reloadBlocked(host: UpdateHost, manual: boolean) {
  if (
    host.editing ||
    host.modalOpen ||
    hasPendingWrites() ||
    document.querySelector('[data-update-busy="true"], [aria-busy="true"]')
  ) {
    return true;
  }

  if (
    !manual &&
    document.activeElement?.matches('textarea, input, select, [contenteditable="true"]')
  ) {
    return true;
  }

  const draft = document.querySelector<HTMLTextAreaElement>('textarea[data-chat-draft]');

  if (!draft?.value) {
    return false;
  }

  return (
    !manual || localStorage.getItem(`fleet_chat_draft:${draft.dataset.chatDraft}`) !== draft.value
  );
}

function fieldChanged(el: Element) {
  if (el instanceof HTMLSelectElement) {
    return Array.from(el.options).some((item) => item.selected !== item.defaultSelected);
  }

  if (el instanceof HTMLInputElement && (el.type === 'checkbox' || el.type === 'radio')) {
    return el.checked !== el.defaultChecked;
  }

  return (
    (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) &&
    el.value !== el.defaultValue
  );
}

export function installAppUpdates(host: UpdateHost, reload = () => window.location.reload()) {
  const current = buildID(document);
  const cleanupPosition = restorePagePosition();
  const worker = window.isSecureContext ? navigator.serviceWorker : undefined;
  const edited = new WeakSet<Element>();
  let registration: ServiceWorkerRegistration | undefined;
  let pending: AbortController | null = null;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;
  let reloading = false;
  let lastResume = Number.NEGATIVE_INFINITY;

  const canCheck = () => !(disposed || reloading || document.hidden) && navigator.onLine;
  const active = (ctrl: AbortController) => !disposed && ctrl === pending;

  const trackEdit = (ev: Event) => {
    const el = ev.target;

    if (
      el instanceof Element &&
      el.matches('textarea:not([data-chat-draft]),input:not([type="search"]),form select')
    ) {
      edited.add(el);
    }
  };

  const hasEditedFields = () => {
    for (const el of document.querySelectorAll('input,textarea,form select')) {
      if (edited.has(el) && fieldChanged(el)) {
        return true;
      }
    }

    return false;
  };

  const blocked = (manual: boolean) => reloadBlocked(host, manual) || hasEditedFields();

  const retryWhenSafe = () => {
    if (!host.updateReady || disposed || document.hidden || !navigator.onLine) {
      return;
    }

    if (blocked(false)) {
      retry = setTimeout(retryWhenSafe, 2000);
    } else {
      void check();
    }
  };

  const applyBuild = (next: string, manual: boolean) => {
    host.updateReady = next !== current;

    if (!(host.updateReady || manual)) {
      sessionStorage.removeItem(attemptedKey);

      return;
    }

    if (blocked(manual)) {
      if (manual) {
        host.toast('Finish editing or sending before refreshing.', 'warn');
      }

      if (host.updateReady) {
        retry = setTimeout(retryWhenSafe, 2000);
      }

      return;
    }

    if (!manual && sessionStorage.getItem(attemptedKey) === next) {
      return;
    }

    saveReloadPosition(host.activeChatChannel, host.activeChatTopic);
    sessionStorage.setItem(attemptedKey, next);
    reloading = true;
    reload();
  };

  const checkWorker = async () => {
    if (!worker) {
      return;
    }

    try {
      if (registration) {
        await registration.update();
      } else {
        registration = await worker.register('/sw.js', { updateViaCache: 'none' });
      }
    } catch (err) {
      host.lastNonFatalError = readErrorMessage(err);
    }
  };

  const startCheck = (manual: boolean) => {
    if (!canCheck()) {
      if (manual) {
        host.toast('Reconnect to refresh Fleet.', 'warn');
      }

      return false;
    }

    if (pending && (!manual || host.refreshingApp)) {
      return false;
    }

    void checkWorker();

    if (!current && manual) {
      host.handleOnline();
    }

    return Boolean(current);
  };

  const failed = (message: string, manual: boolean) => {
    host.lastNonFatalError = message;

    if (manual) {
      host.toast('Could not refresh Fleet. Check your connection and try again.', 'warn');
    }
  };

  async function check(manual = false) {
    if (!startCheck(manual)) {
      return;
    }

    pending?.abort();
    clearTimeout(retry);
    const ctrl = new AbortController();
    pending = ctrl;
    host.refreshingApp = manual;
    const timer = setTimeout(() => ctrl.abort(), 10_000);

    try {
      const next = await probeBuild(ctrl.signal);

      if (active(ctrl) && canCheck()) {
        applyBuild(next, manual);
      }
    } catch (err) {
      if (active(ctrl)) {
        failed(readErrorMessage(err), manual);
      }
    } finally {
      clearTimeout(timer);

      if (pending === ctrl) {
        pending = null;
        host.refreshingApp = false;
      }
    }
  }

  const pause = () => {
    pending?.abort();
    pending = null;
    host.refreshingApp = false;
    lastResume = Number.NEGATIVE_INFINITY;
    clearTimeout(retry);
  };

  const resume = () => {
    if (document.hidden || !navigator.onLine || Date.now() - lastResume < 1000) {
      return;
    }

    lastResume = Date.now();
    host.handleOnline(hasEditedFields());
    void check();
  };

  const onShow = (event: PageTransitionEvent) => {
    if (event.persisted) {
      resume();
    }
  };

  const onVisibility = () => (document.hidden ? pause() : resume());
  const onController = () => void check();

  worker?.addEventListener('controllerchange', onController);
  document.addEventListener('input', trackEdit, true);
  document.addEventListener('visibilitychange', onVisibility);
  window.addEventListener('offline', pause);
  window.addEventListener('pageshow', onShow);
  window.addEventListener('online', resume);
  const timer = setInterval(() => void check(), checkInterval);

  const canReload = () => !(disposed || reloading) && navigator.onLine;

  async function recoverChunkLoad() {
    if (!(canReload() && current)) {
      return false;
    }

    void checkWorker();
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 10_000);

    try {
      const next = await probeBuild(ctrl.signal);

      if (!canReload() || next === current) {
        return false;
      }

      host.updateReady = true;

      if (hasPendingWrites() || sessionStorage.getItem(attemptedKey) === next) {
        return false;
      }

      saveReloadPosition(host.activeChatChannel, host.activeChatTopic);
      sessionStorage.setItem(attemptedKey, next);
      reloading = true;
      reload();

      return true;
    } catch (err) {
      host.lastNonFatalError = readErrorMessage(err);

      return false;
    } finally {
      clearTimeout(timer);
    }
  }

  return {
    initial: check(),
    refresh: () => check(true),
    recoverChunkLoad,
    destroy() {
      disposed = true;
      pending?.abort();
      clearTimeout(retry);
      clearInterval(timer);
      cleanupPosition?.();
      document.removeEventListener('input', trackEdit, true);
      document.removeEventListener('visibilitychange', onVisibility);
      window.removeEventListener('offline', pause);
      window.removeEventListener('pageshow', onShow);
      window.removeEventListener('online', resume);
      worker?.removeEventListener('controllerchange', onController);
      host.updateReady = false;
      host.refreshingApp = false;
    },
  };
}
