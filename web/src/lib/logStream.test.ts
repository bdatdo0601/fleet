import { describe, expect, it } from 'vitest';
import {
  formatLogFullTime,
  formatLogShortTime,
  logSeverityBorderClass,
  logSeverityShortLabel,
  logSeverityVariant,
} from './logStream';

describe('logStream helpers', () => {
  it('maps log severity aliases via shared event severity helpers', () => {
    expect(logSeverityShortLabel('fatal')).toBe('CRIT');
    expect(logSeverityShortLabel('timeout')).toBe('ERR');
    expect(logSeverityShortLabel('warning')).toBe('WARN');
    expect(logSeverityShortLabel('debug')).toBe('INFO');

    expect(logSeverityVariant('err')).toBe('danger');
    expect(logSeverityVariant('warning')).toBe('warn');
    expect(logSeverityVariant('info')).toBe('neutral');

    expect(logSeverityBorderClass('fatal')).toContain('border-l-danger-text');
    expect(logSeverityBorderClass('warn')).toContain('border-l-warn-text');
    expect(logSeverityBorderClass('info')).toContain('border-l-transparent');
  });

  it('re-exports event time formatters', () => {
    expect(formatLogShortTime('')).toBe('--:--');
    expect(formatLogFullTime('')).toBe('');
  });
});
