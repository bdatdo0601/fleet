import { render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import ToolsView from './ToolsView.svelte';

setupFleetTestServer();

describe('ToolsView', () => {
  it('renders unified Skill Packs from /v1/tools/admin/packs', async () => {
    testServer.use(
      http.get('/v1/tools/admin/packs', () =>
        HttpResponse.json({
          packs: [
            {
              slug: 'fleet-vault',
              title: 'Fleet Vault',
              description: 'Primary Obsidian vault',
              runtime: 'builtin',
              enabled: true,
              tool_count: 1,
              tools: [
                {
                  id: 'vault.read',
                  pack: 'fleet-vault',
                  name: 'read',
                  description: 'Read a note',
                  effect: 'query',
                },
              ],
            },
          ],
        })
      ),
      http.get('/v1/tools/packs/fleet-vault', () =>
        HttpResponse.json({ slug: 'fleet-vault', content: '# Vault Skill' })
      )
    );

    render(ToolsView, { props: { subRoute: '' } });

    expect(await screen.findByRole('heading', { name: 'Tools' })).toBeTruthy();
    expect(await screen.findByText('vault.read')).toBeTruthy();
  });
});
