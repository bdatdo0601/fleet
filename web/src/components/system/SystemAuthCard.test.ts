import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import { setupFleetTestServer } from '../../test-server.test-utils';
import SystemAuthCard from './SystemAuthCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('SystemAuthCard', () => {
  it('renders auth overview metadata, protected plugin table, SSH CA pubkey, and Sign Out link', () => {
    render(SystemAuthCard, {
      authStatus: {
        config: {
          enabled: true,
          issuer: 'https://auth.fleet.example.com',
          client_id: 'client-123',
          cookie_domain: '.fleet.example.com',
          session_ttl_days: 7,
          require_cli_admin_session: true,
          cli_admin_session_ttl_minutes: 60,
        },
        jwks_kid: 'kid-abc',
        ssh_ca_pub: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest',
        has_ssh_ca: true,
        revocation_epoch: 4,
        device: 'laptop',
        mesh_domain: 'fleet.example.com',
        callback_url: 'https://fleet.example.com/_fleet/auth/callback',
        active_devices: 4,
        revoked_devices: 1,
        identity: {
          actor_type: 'human',
          sub: 'pocket-1',
          email: 'dat@example.com',
          groups: ['admin'],
        },
        plugins: [
          {
            name: 'pocket-id',
            subdomain: 'auth',
            exposure: 'mesh_only',
            auth_mode: 'none',
            cookie_scope: 'parent',
            issuer_exempt: true,
          },
          {
            name: 'big-boi',
            subdomain: 'bigboi',
            exposure: 'mesh_only',
            auth_mode: 'sso',
            cookie_scope: 'parent',
            groups: ['big_boi_admin'],
            machine_paths: ['/healthz', '/mcp'],
          },
        ],
      },
    });

    expect(screen.getByText('Auth & Security Overview')).toBeTruthy();
    expect(screen.getByText('OIDC Enabled')).toBeTruthy();
    expect(screen.getByText('SSH CA Ready')).toBeTruthy();
    expect(screen.getByText('Epoch #4')).toBeTruthy();
    expect(screen.getByText('4 active · 1 revoked')).toBeTruthy();
    expect(screen.getByText('https://auth.fleet.example.com')).toBeTruthy();
    expect(screen.getByText('https://fleet.example.com/_fleet/auth/callback')).toBeTruthy();
    expect(screen.getByText(/dat@example\.com \(human · admin\)/)).toBeTruthy();
    expect(screen.getByText('kid-abc')).toBeTruthy();
    expect(screen.getByText('Required (60m TTL)')).toBeTruthy();
    expect(screen.getByText('Protected Edge Surfaces')).toBeTruthy();
    expect(screen.getByText('bigboi.fleet.example.com')).toBeTruthy();
    expect(screen.getByText('big_boi_admin')).toBeTruthy();
    expect(screen.getByText('IdP Exempt')).toBeTruthy();

    const signOut = screen.getByRole('link', { name: 'Sign Out' });

    expect(signOut.getAttribute('href')).toBe('/_fleet/auth/logout');
  });
});
