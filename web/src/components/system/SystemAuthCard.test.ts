import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import { setupFleetTestServer } from '../../test-server.test-utils';
import SystemAuthCard from './SystemAuthCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('SystemAuthCard', () => {
  it('renders enabled OIDC SSO, signed-in human user, SSH CA pubkey, and Sign Out link', () => {
    render(SystemAuthCard, {
      authStatus: {
        config: {
          enabled: true,
          issuer: 'https://auth.fleet.example.com',
          require_cli_admin_session: true,
          cli_admin_session_ttl_minutes: 60,
        },
        jwks_kid: 'kid-abc',
        ssh_ca_pub: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest',
        has_ssh_ca: true,
        revocation_epoch: 4,
        device: 'laptop',
        identity: {
          actor_type: 'human',
          sub: 'pocket-1',
          email: 'dat@example.com',
          groups: ['admin'],
        },
      },
    });

    expect(screen.getByText('OIDC Enabled')).toBeTruthy();
    expect(screen.getByText('SSH CA Ready')).toBeTruthy();
    expect(screen.getByText('https://auth.fleet.example.com')).toBeTruthy();
    expect(screen.getByText(/dat@example\.com \(human · admin\)/)).toBeTruthy();
    expect(screen.getByText('kid-abc')).toBeTruthy();
    expect(screen.getByText('Required (60m TTL)')).toBeTruthy();

    const signOut = screen.getByRole('link', { name: 'Sign Out' });

    expect(signOut.getAttribute('href')).toBe('/_fleet/auth/logout');
  });
});
