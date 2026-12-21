import { describe, expect, it } from 'vitest';
import {
  buildPolyline,
  chartBarHeight,
  chartSlotGeometry,
  chartY,
  insightVariant,
  maxSeriesValue,
  TELEMETRY_WINDOW_OPTIONS,
  TIMELINE_CHART_GEOMETRY,
} from './telemetry';

describe('telemetry chart and window helpers', () => {
  it('exposes the shared telemetry window options', () => {
    expect(TELEMETRY_WINDOW_OPTIONS.map((opt) => opt.id)).toEqual(['1h', '6h', '24h', '7d', '30d']);
  });

  it('maps insight severities to badge variants', () => {
    expect(insightVariant('danger')).toBe('danger');
    expect(insightVariant('warn')).toBe('warn');
    expect(insightVariant('info')).toBe('info');
  });

  it('computes max series value with fallback and multiplier', () => {
    expect(maxSeriesValue([], (x: number) => x, 5)).toBe(5);
    expect(maxSeriesValue([0, 0], (x) => x, 5)).toBe(5);
    expect(maxSeriesValue([2, 10, 4], (x) => x, 1)).toBe(10);
    expect(maxSeriesValue([2, 10], (x) => x, 1, 1.1)).toBeCloseTo(11);
  });

  it('builds SVG polyline coordinate strings', () => {
    const points = [
      { cx: 10.24, y: 50.66 },
      { cx: 20.5, y: 12.1 },
    ];

    expect(buildPolyline(points, (p) => p.y)).toBe('10.2,50.7 20.5,12.1');
  });

  it('computes chart Y coordinates, bar heights, and slot geometry', () => {
    const { padL, padT, plotW, plotH } = TIMELINE_CHART_GEOMETRY;

    expect(chartY(0, 100)).toBe(padT + plotH);
    expect(chartY(100, 100)).toBe(padT);
    expect(chartY(150, 100, true)).toBe(padT);
    expect(chartY(-20, 100, true)).toBe(padT + plotH);
    expect(chartBarHeight(50, 100)).toBe(plotH / 2);

    const slots = chartSlotGeometry(4, 24, 0.72);

    expect(slots.slotW).toBe(plotW / 4);
    expect(slots.barW).toBe(24);
    expect(slots.cxAt(0)).toBe(padL + slots.slotW / 2);
  });
});
