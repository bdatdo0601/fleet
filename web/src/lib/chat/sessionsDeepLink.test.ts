// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { resolveSessionDeepLink } from './sessionsDeepLink';

const CONV_ID = '74bf2893-9a8f-4f6b-ab24-e3de5a7d9cbc';
const APP_URL = `https://antigravity.google.com/r/48240b1a-v2?p=c%2F${CONV_ID}`;
const REX_URL = `https://antigravity.google.com/r/rex-inst-99?p=c%2F${CONV_ID}`;

describe('resolveSessionDeepLink for Antigravity', () => {
  it('routes antigravity:app directly to antigravity.google.com/r/ across ios, android, and macos', () => {
    for (const platform of ['ios', 'android', 'macos'] as const) {
      const link = resolveSessionDeepLink(
        {
          session_id: `laptop:antigravity:${CONV_ID.slice(0, 12)}`,
          harness: 'antigravity',
          backend: 'app',
          full_raw_id: CONV_ID,
          remote_url: APP_URL,
          effective_capabilities: { remote_ui: 'antigravity_app_web' },
        },
        {},
        { platform }
      );

      expect(link.kind).toBe('web');
      expect(link.label).toBe('Antigravity ↗');
      expect(link.url).toBe(APP_URL);
      expect(link.rexTarget).toBeNull();
      expect(link.appUrl).toBe('');
    }
  });

  it('prefers Antigravity app over Rex for antigravity:rex while keeping Rex metadata in Details', () => {
    for (const remoteUI of ['antigravity_remote_control', 'rex_terminal'] as const) {
      const ios = resolveSessionDeepLink(
        {
          session_id: 'laptop:antigravity:rex-1',
          device: 'laptop',
          harness: 'antigravity',
          backend: 'rex',
          name: 'agy-fix',
          full_raw_id: CONV_ID,
          remote_url: REX_URL,
          rex_session: 'agy-fix-sess',
          rex_block: 'blk-42',
          effective_capabilities: { remote_ui: remoteUI },
        },
        { laptop: '10.213.0.2' },
        { platform: 'ios' }
      );

      expect(ios.kind).toBe('web');
      expect(ios.label).toBe('Antigravity ↗');
      expect(ios.url).toBe(REX_URL);
      expect(ios.appUrl).toBe('rex://');
      expect(ios.appLabel).toBe('Rex ↗');
      expect(ios.rexTarget?.session).toBe('agy-fix-sess');
      expect(ios.rexTarget?.block).toBe('blk-42');

      const android = resolveSessionDeepLink(
        {
          session_id: 'laptop:antigravity:rex-1',
          device: 'laptop',
          harness: 'antigravity',
          backend: 'rex',
          name: 'agy-fix',
          full_raw_id: CONV_ID,
          remote_url: REX_URL,
          rex_session: 'agy-fix-sess',
          rex_block: 'blk-42',
          effective_capabilities: { remote_ui: remoteUI },
        },
        { laptop: '10.213.0.2' },
        { platform: 'android' }
      );

      expect(android.kind).toBe('web');
      expect(android.url).toBe(REX_URL);
      expect(android.appUrl).toBe(
        'rexpocket://open?host=10.213.0.2&device=laptop&session=agy-fix-sess&block=blk-42'
      );
      expect(android.appLabel).toBe('RexPocket ↗');
    }
  });

  it('routes antigravity:rex without rex metadata to Antigravity app for both new and legacy remote_ui', () => {
    for (const remoteUI of ['antigravity_remote_control', 'none'] as const) {
      const link = resolveSessionDeepLink(
        {
          session_id: 'laptop:antigravity:rex-no-meta',
          harness: 'antigravity',
          backend: 'rex',
          full_raw_id: CONV_ID,
          remote_url: REX_URL,
          effective_capabilities: { remote_ui: remoteUI },
        },
        {},
        { platform: 'android' }
      );

      expect(link.kind).toBe('web');
      expect(link.label).toBe('Antigravity ↗');
      expect(link.url).toBe(REX_URL);
      expect(link.rexTarget).toBeNull();
    }
  });

  it('normalizes antigravity.google remote links onto antigravity.google.com', () => {
    const link = resolveSessionDeepLink({
      session_id: 'laptop:antigravity:norm-1',
      harness: 'antigravity',
      backend: 'app',
      remote_url: `https://antigravity.google/r/48240b1a-v2?p=c%2F${CONV_ID}`,
      effective_capabilities: { remote_ui: 'antigravity_app_web' },
    });

    expect(link.url).toBe(APP_URL);
  });

  it('falls back to https://antigravity.google.com when remote_url is absent', () => {
    const link = resolveSessionDeepLink({
      session_id: 'laptop:antigravity:fallback-1',
      harness: 'antigravity',
      backend: 'app',
      full_raw_id: CONV_ID,
      effective_capabilities: { remote_ui: 'antigravity_app_web' },
    });

    expect(link.kind).toBe('web');
    expect(link.label).toBe('Antigravity ↗');
    expect(link.url).toBe('https://antigravity.google.com');
    expect(link.copyText).toBe(CONV_ID);
  });
});
