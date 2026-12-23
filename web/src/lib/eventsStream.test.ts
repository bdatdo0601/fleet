// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { decodeFleetEvent, filterEvents, mergeLiveEvents } from './eventsStream';

describe('eventsStream helpers', () => {
  it('decodes valid FleetEvent JSON including tags, trust, and decision', () => {
    const raw = JSON.stringify({
      id: 42,
      type: 'github.pr.opened',
      severity: 'warn',
      source: 'github:webhook',
      tags: ['pr', 123, 'review'],
      trust: { verdict: 'TRUSTED', source: 'rule:repo' },
      entity: { repo: 'fleet' },
      payload: { pr: 9 },
      decision: {
        id: 7,
        stage: 'triage',
        outcome: 'notify',
        channel_id: 'work',
        metadata: { score: 0.9 },
        created_at: '2026-12-20T00:00:00Z',
      },
      created_at: '2026-12-20T00:00:00Z',
    });

    const decoded = decodeFleetEvent(raw);

    expect(decoded).not.toBeNull();
    expect(decoded?.id).toBe(42);
    expect(decoded?.tags).toEqual(['pr', 'review']);
    expect(decoded?.trust).toEqual({ verdict: 'trusted', source: 'rule:repo' });
    expect(decoded?.decision?.outcome).toBe('notify');
    expect(decoded?.decision?.metadata).toEqual({ score: 0.9 });
  });

  it('rejects malformed or incomplete event JSON', () => {
    expect(decodeFleetEvent('{bad json')).toBeNull();
    expect(decodeFleetEvent(JSON.stringify({ id: 0, type: 'agent.idle' }))).toBeNull();
    expect(decodeFleetEvent(JSON.stringify({ id: 10, type: '   ' }))).toBeNull();
  });

  it('merges and filters live events by severity, domain prefix, and query', () => {
    const merged = mergeLiveEvents(
      [
        {
          id: 1,
          type: 'bigboi.github.pr.merged',
          severity: 'info',
          source: 'github',
          title: 'PR merged',
          created_at: '2026-12-20T00:00:00Z',
        },
      ],
      [
        {
          id: 2,
          type: 'infra.error',
          severity: 'error',
          source: 'node',
          title: 'Disk full',
          created_at: '2026-12-20T00:01:00Z',
        },
      ]
    );

    expect(merged.map((e) => e.id)).toEqual([2, 1]);
    expect(
      filterEvents(merged, { severity: 'all', typePrefix: 'github.', query: '' }).map((e) => e.id)
    ).toEqual([1]);
    expect(
      filterEvents(merged, { severity: 'error', typePrefix: '', query: 'disk' }).map((e) => e.id)
    ).toEqual([2]);
  });
});
