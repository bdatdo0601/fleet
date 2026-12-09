export interface DigestReadObserverOptions {
  dwellMs?: number;
  batchMs?: number;
  isActive: () => boolean;
  onConfirmRead: (ids: string[]) => void;
}

export interface DigestReadObserver {
  observe: (node: Element, id: string) => () => void;
  syncActivity: () => void;
  suppress: (id: string) => void;
  clearSuppressed: () => void;
  destroy: () => void;
}

const noopCleanup = () => undefined;

export function createDigestReadObserver(options: DigestReadObserverOptions) {
  const dwellMs = options.dwellMs ?? 1000;
  const batchMs = options.batchMs ?? 150;

  const elementToId = new Map<Element, string>();
  const intersectingIds = new Set<string>();
  const pendingTimers = new Map<string, ReturnType<typeof setTimeout>>();
  const confirmedIds = new Set<string>();
  const suppressedIds = new Set<string>();
  const batchedIds = new Set<string>();
  let flushTimer: ReturnType<typeof setTimeout> | null = null;
  let destroyed = false;

  const clearPendingTimer = (id: string) => {
    const t = pendingTimers.get(id);

    if (t !== undefined) {
      clearTimeout(t);
      pendingTimers.delete(id);
    }
  };

  const flushBatch = () => {
    flushTimer = null;

    if (destroyed || batchedIds.size === 0) {
      return;
    }

    const ids = [...batchedIds];
    batchedIds.clear();
    options.onConfirmRead(ids);
  };

  const scheduleFlush = () => {
    if (flushTimer !== null || destroyed) {
      return;
    }

    flushTimer = setTimeout(flushBatch, batchMs);
  };

  const scheduleDwell = (id: string) => {
    if (
      destroyed ||
      !options.isActive() ||
      !intersectingIds.has(id) ||
      confirmedIds.has(id) ||
      suppressedIds.has(id) ||
      pendingTimers.has(id)
    ) {
      return;
    }

    const timer = setTimeout(() => {
      pendingTimers.delete(id);

      if (destroyed || !intersectingIds.has(id) || !options.isActive() || suppressedIds.has(id)) {
        return;
      }

      confirmedIds.add(id);
      batchedIds.add(id);
      scheduleFlush();
    }, dwellMs);

    pendingTimers.set(id, timer);
  };

  const handleEntry = (entry: IntersectionObserverEntry) => {
    const id = elementToId.get(entry.target);

    if (!id) {
      return;
    }

    const ratioOK = !Number.isFinite(entry.intersectionRatio) || entry.intersectionRatio >= 0.5;

    if (entry.isIntersecting && ratioOK) {
      intersectingIds.add(id);
      scheduleDwell(id);
    } else {
      intersectingIds.delete(id);
      clearPendingTimer(id);
    }
  };

  const observer =
    typeof IntersectionObserver !== 'undefined'
      ? new IntersectionObserver(
          (entries) => {
            if (destroyed) {
              return;
            }

            for (const entry of entries) {
              handleEntry(entry);
            }
          },
          { threshold: 0.5 }
        )
      : null;

  const isIdStillObserved = (id: string) => {
    for (const otherId of elementToId.values()) {
      if (otherId === id) {
        return true;
      }
    }

    return false;
  };

  return {
    observe(node: Element, rawId: string) {
      const id = rawId.trim();

      if (destroyed || !id) {
        return noopCleanup;
      }

      elementToId.set(node, id);
      observer?.observe(node);

      return () => {
        observer?.unobserve(node);
        elementToId.delete(node);

        if (!isIdStillObserved(id)) {
          intersectingIds.delete(id);
          clearPendingTimer(id);
        }
      };
    },
    syncActivity() {
      if (destroyed) {
        return;
      }

      if (!options.isActive()) {
        for (const id of [...pendingTimers.keys()]) {
          clearPendingTimer(id);
        }

        return;
      }

      for (const id of intersectingIds) {
        scheduleDwell(id);
      }
    },
    suppress(rawId: string) {
      const id = rawId.trim();

      if (!id) {
        return;
      }

      confirmedIds.delete(id);
      batchedIds.delete(id);
      clearPendingTimer(id);
      suppressedIds.add(id);
    },
    clearSuppressed() {
      suppressedIds.clear();
    },
    destroy() {
      destroyed = true;
      observer?.disconnect();
      elementToId.clear();
      intersectingIds.clear();

      for (const timer of pendingTimers.values()) {
        clearTimeout(timer);
      }

      pendingTimers.clear();

      if (flushTimer !== null) {
        clearTimeout(flushTimer);
        flushTimer = null;
      }

      batchedIds.clear();
    },
  } satisfies DigestReadObserver;
}
