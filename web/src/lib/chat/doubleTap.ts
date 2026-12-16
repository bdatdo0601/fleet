/**
 * Double-tap / double-click detection for chat message bubbles.
 *
 * Mouse users get the native `dblclick` event. Touch browsers (notably iOS
 * Safari) do not reliably emit `dblclick`, so touch pointers are paired
 * manually: two taps within `maxDelayMs` and `maxDistancePx` count as one
 * double tap. A native `dblclick` that follows a handled touch double tap is
 * ignored so the action fires once.
 */

export const DOUBLE_TAP_MAX_DELAY_MS = 320;
export const DOUBLE_TAP_MAX_DISTANCE_PX = 24;

const INTERACTIVE_SELECTOR = [
  'a',
  'button',
  'input',
  'textarea',
  'select',
  'option',
  'label',
  'summary',
  'iframe',
  'video',
  'audio',
  '[contenteditable]:not([contenteditable="false"])',
  '[role="button"]',
  '[role="link"]',
  '[role="menuitem"]',
  '[data-no-double-tap]',
].join(',');

export interface TapPoint {
  x: number;
  y: number;
  time: number;
}

export interface DoubleTapOptions {
  maxDelayMs?: number;
  maxDistancePx?: number;
}

export function isInteractiveTapTarget(target: EventTarget | null, root?: Element | null) {
  if (!(target instanceof Element)) {
    return false;
  }

  const hit = target.closest(INTERACTIVE_SELECTOR);

  return Boolean(hit && (!root || root.contains(hit)));
}

export function createDoubleTapDetector(options: DoubleTapOptions = {}) {
  const maxDelayMs = options.maxDelayMs ?? DOUBLE_TAP_MAX_DELAY_MS;
  const maxDistancePx = options.maxDistancePx ?? DOUBLE_TAP_MAX_DISTANCE_PX;

  let lastTap: TapPoint | null = null;
  let lastFiredAt = Number.NEGATIVE_INFINITY;

  return {
    tap(point: TapPoint) {
      const prev = lastTap;

      if (
        prev &&
        point.time - prev.time <= maxDelayMs &&
        Math.hypot(point.x - prev.x, point.y - prev.y) <= maxDistancePx
      ) {
        lastTap = null;
        lastFiredAt = point.time;

        return true;
      }

      lastTap = point;

      return false;
    },

    acceptDblClick(time: number) {
      return time - lastFiredAt > maxDelayMs * 2;
    },

    reset() {
      lastTap = null;
    },
  };
}
