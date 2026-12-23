import { cleanup, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { formatMCPExposureBadge } from '../lib/chat/settings';
import { appStore } from '../lib/stores/app.svelte';
import { buildOverviewPayload, setupFleetTestServer, testServer } from '../test-server.test-utils';
import SkillsView from './SkillsView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('SkillsView & MCP exposure badges', () => {
  it('renders fleet_delivery, fleet_tags, fleet_repos, and local_mcp_servers badges', async () => {
    testServer.use(
      http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
      http.get('/v1/tools/admin/packs', () =>
        HttpResponse.json({
          packs: [
            {
              slug: 'big-boi',
              runtime: 'daemon',
              skill_name: 'gpu-deploy',
              enabled: true,
              tool_count: 3,
            },
          ],
        })
      ),
      http.get('/v1/assistant/skills', () =>
        HttpResponse.json({
          skills: [
            {
              name: 'gpu-deploy',
              description: 'Deploy GPU workers',
              plugin_name: 'big-boi',
              exposure: 'personal_devices',
              fleet_delivery: 'mcp',
              fleet_tags: ['laptop', 'gpu'],
              fleet_repos: ['fleet'],
              mcp_servers: ['datadog'],
              local_mcp_servers: ['chrome'],
            },
          ],
        })
      )
    );

    window.location.hash = '#skills/library';
    await appStore.refresh();

    render(SkillsView);

    await screen.findByText('gpu-deploy');
    expect(screen.getByText('plugin:big-boi')).toBeTruthy();
    expect(screen.getByText('scope:personal_devices')).toBeTruthy();
    expect(screen.getByText('delivery:mcp')).toBeTruthy();
    expect(screen.getByText('tag:laptop')).toBeTruthy();
    expect(screen.getByText('tag:gpu')).toBeTruthy();
    expect(screen.getByText('repo:fleet')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'pack:big-boi (3) →' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'mcp:datadog →' })).toBeTruthy();
    expect(screen.getByText('local-mcp:chrome')).toBeTruthy();
  });

  it('formats tagged MCP exposure badges cleanly', () => {
    expect(
      formatMCPExposureBadge({
        name: 'dd',
        exposure: 'tagged',
        fleet_tags: ['laptop', 'work'],
        require_personal: false,
      })
    ).toEqual({
      text: 'tagged: laptop,work (any profile)',
      variant: 'ok',
    });

    expect(formatMCPExposureBadge({ name: 'pv', exposure: 'personal_devices' })).toEqual({
      text: 'personal_devices',
      variant: 'ok',
    });

    expect(formatMCPExposureBadge({ name: 'priv' })).toEqual({
      text: 'assistant_only',
      variant: 'neutral',
    });
  });
});
