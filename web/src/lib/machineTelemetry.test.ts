import { describe, expect, it } from 'vitest';
import { formatCpuPct, formatUptime } from './machineTelemetry';

describe('machineTelemetry formatters', () => {
  it('delegates formatCpuPct to formatPct', () => {
    expect(formatCpuPct(12.34)).toBe('12.3%');
    expect(formatCpuPct(undefined)).toBe('0.0%');
  });

  it('formats uptime using formatDuration with em-dash for zero', () => {
    expect(formatUptime(0)).toBe('—');
    expect(formatUptime(undefined)).toBe('—');
    expect(formatUptime(45)).toBe('45s');
    expect(formatUptime(3720)).toBe('1h2m');
    expect(formatUptime(90_000)).toBe('1d1h');
  });
});
