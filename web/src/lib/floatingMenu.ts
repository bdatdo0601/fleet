export const MOBILE_SHEET_BREAKPOINT = 640;

export function isMobileMenuViewport(
  width: number = 'window' in globalThis ? window.innerWidth : 1024
) {
  return width < MOBILE_SHEET_BREAKPOINT;
}

export interface MenuRect {
  top: number;
  bottom: number;
  left: number;
  right: number;
}

export interface MenuSize {
  width: number;
  height: number;
}

export interface MenuViewport {
  width: number;
  height: number;
}

export interface FloatingMenuPosition {
  top: number;
  left: number;
  maxHeight: number;
  placement: 'bottom' | 'top';
}

export function computeFloatingMenuPosition(
  anchor: MenuRect,
  menuSize: MenuSize,
  viewport: MenuViewport,
  align: 'left' | 'right' = 'left',
  margin = 8,
  gap = 4
) {
  const usableWidth = Math.max(120, viewport.width - margin * 2);
  const effectiveWidth = Math.min(menuSize.width || 220, usableWidth);
  const rawLeft = align === 'right' ? anchor.right - effectiveWidth : anchor.left;
  const maxLeft = Math.max(margin, viewport.width - margin - effectiveWidth);
  const left = Math.max(margin, Math.min(rawLeft, maxLeft));

  const spaceBelow = Math.max(0, viewport.height - margin - (anchor.bottom + gap));
  const spaceAbove = Math.max(0, anchor.top - gap - margin);
  const measuredHeight = Math.max(0, menuSize.height);

  const flipTop = measuredHeight > spaceBelow && spaceAbove > spaceBelow;
  const placement: 'bottom' | 'top' = flipTop ? 'top' : 'bottom';
  const available = placement === 'top' ? spaceAbove : spaceBelow;

  const maxHeight = Math.max(
    120,
    Math.min(viewport.height - margin * 2, available || viewport.height - margin * 2)
  );

  const clampedHeight = Math.min(measuredHeight || maxHeight, maxHeight);

  const rawTop = placement === 'top' ? anchor.top - gap - clampedHeight : anchor.bottom + gap;
  const maxTop = Math.max(margin, viewport.height - margin - clampedHeight);
  const top = Math.max(margin, Math.min(rawTop, maxTop));

  return {
    top: Math.round(top),
    left: Math.round(left),
    maxHeight: Math.round(maxHeight),
    placement,
  } satisfies FloatingMenuPosition;
}
