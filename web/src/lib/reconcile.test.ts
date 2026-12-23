// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { deepEqual, reconcileKeyedArray, reconcileValue } from './reconcile';

interface ReconcileTestSnapshot {
  server: { uptime_seconds: number; version: string };
  agents: { live: number; waiting: number };
  memory: { active: number; pending: number };
  optional_err?: string;
}

describe('reconcile helpers', () => {
  it('checks deep equality across primitives, arrays, and nested records', () => {
    expect(deepEqual({ a: 1, b: ['x', { c: true }] }, { a: 1, b: ['x', { c: true }] })).toBe(true);
    expect(deepEqual({ a: 1, b: ['x', { c: true }] }, { a: 1, b: ['x', { c: false }] })).toBe(
      false
    );
    expect(deepEqual({ a: 1, b: 2 }, { a: 1 })).toBe(false);
    expect(deepEqual(Number.NaN, Number.NaN)).toBe(true);
  });

  it('patches records in place, preserves unchanged branches, and removes missing keys', () => {
    const nestedUnchanged = { active: 4, pending: 2 };
    const nestedChanged = { live: 1, waiting: 0 };

    const current: ReconcileTestSnapshot = {
      server: { uptime_seconds: 100, version: '1.0.0' },
      agents: nestedChanged,
      memory: nestedUnchanged,
      optional_err: 'stale error',
    };

    const next: ReconcileTestSnapshot = {
      server: { uptime_seconds: 115, version: '1.0.0' },
      agents: { live: 2, waiting: 1 },
      memory: { active: 4, pending: 2 },
    };

    const result = reconcileValue(current, next);
    expect(result).toBe(current);
    expect(result.server.uptime_seconds).toBe(115);
    expect(result.agents).toBe(nestedChanged);
    expect(result.agents.live).toBe(2);
    expect(result.agents.waiting).toBe(1);
    expect(result.memory).toBe(nestedUnchanged);
    expect('optional_err' in result).toBe(false);
  });

  it('handles null to object and object to null transitions', () => {
    const obj = { ok: true };
    expect(reconcileValue<{ ok: boolean } | null>(null, obj)).toBe(obj);
    expect(reconcileValue<{ ok: boolean } | null>(obj, null)).toBeNull();
  });

  it('reconciles arrays in place without mutating when identical', () => {
    const current = [
      { id: 1, label: 'a' },
      { id: 2, label: 'b' },
    ];

    const item0 = current[0];
    const item1 = current[1];

    const resSame = reconcileValue(current, [
      { id: 1, label: 'a' },
      { id: 2, label: 'b' },
    ]);

    expect(resSame).toBe(current);
    expect(resSame[0]).toBe(item0);
    expect(resSame[1]).toBe(item1);

    const resChanged = reconcileValue(current, [{ id: 1, label: 'a2' }]);

    expect(resChanged).toBe(current);
    expect(resChanged).toHaveLength(1);
    expect(resChanged[0]).toBe(item0);
    expect(resChanged[0].label).toBe('a2');
  });

  it('reconciles keyed arrays in place when order matches and preserves item refs on reorder/insert/remove', () => {
    const a = { id: 'a', count: 1, meta: { tag: 'x' } };
    const b = { id: 'b', count: 2, meta: { tag: 'y' } };
    const current = [a, b];

    const sameOrderRes = reconcileKeyedArray(
      current,
      [
        { id: 'a', count: 1, meta: { tag: 'x' } },
        { id: 'b', count: 3, meta: { tag: 'y' } },
      ],
      (x) => x.id
    );

    expect(sameOrderRes).toBe(current);
    expect(sameOrderRes[0]).toBe(a);
    expect(sameOrderRes[1]).toBe(b);
    expect(b.count).toBe(3);

    const reordered = reconcileKeyedArray(
      current,
      [
        { id: 'b', count: 3, meta: { tag: 'y' } },
        { id: 'c', count: 4, meta: { tag: 'z' } },
        { id: 'a', count: 1, meta: { tag: 'x' } },
      ],
      (x) => x.id
    );

    expect(reordered).not.toBe(current);
    expect(reordered[0]).toBe(b);
    expect(reordered[1]).toEqual({ id: 'c', count: 4, meta: { tag: 'z' } });
    expect(reordered[2]).toBe(a);
  });

  it('avoids aliasing duplicate keys in keyed arrays', () => {
    const first = { id: 'dup', v: 1 };
    const current = [first];

    const next = reconcileKeyedArray(
      current,
      [
        { id: 'dup', v: 10 },
        { id: 'dup', v: 20 },
      ],
      (x) => x.id
    );

    expect(next).toHaveLength(2);
    expect(next[0]).toBe(first);
    expect(next[0].v).toBe(10);
    expect(next[1]).not.toBe(first);
    expect(next[1].v).toBe(20);
  });
});
