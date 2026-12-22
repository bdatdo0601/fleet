import { describe, expect, it } from 'vitest';
import { computeVirtualWindow, pruneMeasuredHeights, shouldLoadMore } from './virtualList';

describe('virtualList helpers', () => {
  it('computes visible slice with measured heights and overscan', () => {
    const keys = Array.from({ length: 100 }, (_, i) => `k:${i}`);

    const heights = new Map<string, number>([
      ['k:0', 40],
      ['k:1', 60],
    ]);

    const win = computeVirtualWindow({
      keys,
      expandedKeys: new Set(['k:2']),
      heights,
      scrollTop: 0,
      viewportHeight: 300,
      collapsedEstimate: 30,
      expandedEstimate: 120,
      overscan: 2,
    });

    expect(win.startIndex).toBe(0);
    expect(win.endIndex).toBeGreaterThan(5);
    expect(win.endIndex).toBeLessThan(20);
    expect(win.offsetTop).toBe(0);
    expect(win.totalHeight).toBe(40 + 60 + 120 + 97 * 30);
  });

  it('detects when scroll position nears end of list', () => {
    expect(shouldLoadMore(600, 400, 1200, 280)).toBe(true);
    expect(shouldLoadMore(100, 400, 1200, 280)).toBe(false);
    expect(shouldLoadMore(0, 0, 1200, 280)).toBe(false);
  });

  it('prunes stale height entries and honors maxEntries threshold', () => {
    const heights = new Map<string, number>([
      ['a', 40],
      ['b', 50],
      ['c', 60],
    ]);

    pruneMeasuredHeights(heights, ['a', 'b'], 10);
    expect(heights.size).toBe(3);

    pruneMeasuredHeights(heights, ['a', 'b'], 0);
    expect([...heights.keys()]).toEqual(['a', 'b']);

    pruneMeasuredHeights(heights, [], 10);
    expect(heights.size).toBe(0);
  });
});
