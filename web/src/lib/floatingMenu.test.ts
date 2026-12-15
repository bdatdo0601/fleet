import { describe, expect, it } from 'vitest';
import { computeFloatingMenuPosition, isMobileMenuViewport } from './floatingMenu';

describe('floatingMenu', () => {
  it('computes viewport-clamped floating coordinates and flips upward near bottom edge', () => {
    const bottom = computeFloatingMenuPosition(
      { top: 40, bottom: 72, left: 20, right: 120 },
      { width: 220, height: 180 },
      { width: 800, height: 600 },
      'left'
    );

    expect(bottom).toEqual({ top: 76, left: 20, maxHeight: 516, placement: 'bottom' });

    const flipped = computeFloatingMenuPosition(
      { top: 520, bottom: 552, left: 680, right: 790 },
      { width: 240, height: 200 },
      { width: 800, height: 600 },
      'right'
    );

    expect(flipped.placement).toBe('top');
    expect(flipped.left).toBe(550);
    expect(flipped.top).toBe(316);
  });

  it('detects mobile sheet viewport below 640px', () => {
    expect(isMobileMenuViewport(375)).toBe(true);
    expect(isMobileMenuViewport(640)).toBe(false);
  });
});
