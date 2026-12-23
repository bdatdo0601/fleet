import { fireEvent, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { mockPostJson, setupFleetTestServer, testServer } from '../test-server.test-utils';
import ToolsView from './ToolsView.svelte';

setupFleetTestServer();

describe('ToolsView', () => {
  it('renders Tool Packs with associated skill configuration link', async () => {
    testServer.use(
      http.get('/v1/tools/admin/packs', () =>
        HttpResponse.json({
          packs: [
            {
              slug: 'fleet-vault',
              title: 'Fleet Vault',
              description: 'Primary Obsidian vault',
              runtime: 'builtin',
              skill_name: 'fleet-vault',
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
      http.get('/v1/assistant/skills', () =>
        HttpResponse.json({
          skills: [
            {
              name: 'fleet-vault',
              description: 'Vault skill instructions',
              tool_packs: ['fleet-vault'],
            },
          ],
        })
      ),
      http.get('/v1/tools/packs/fleet-vault', () =>
        HttpResponse.json({ slug: 'fleet-vault', content: '# Vault Skill' })
      )
    );

    render(ToolsView, { props: { subRoute: '', embedded: false } });

    expect(await screen.findByRole('heading', { name: 'Tools' })).toBeTruthy();
    expect(await screen.findByText('vault.read')).toBeTruthy();
    expect(await screen.findByText('Associated Skill Configuration')).toBeTruthy();
    expect(await screen.findByRole('button', { name: 'Configure Skill →' })).toBeTruthy();
  });

  it('hosts MCP Integrations and Sandbox & Host runtime settings tabs', async () => {
    let configPosts = 0;

    testServer.use(
      http.get('/v1/tools/admin/packs', () => HttpResponse.json({ packs: [] })),
      http.get('/v1/assistant/skills', () => HttpResponse.json({ skills: [] })),
      http.get('/v1/assistant/config', () =>
        HttpResponse.json({
          config: {
            enabled: true,
            mcp_servers: [],
            sandbox: { enabled: true, code_mode: 'code_only' },
            host_access: { enabled: true, paths: [] },
          },
        })
      ),
      http.get('/v1/assistant/mcp', () => HttpResponse.json({ servers: [], statuses: [] })),
      http.post('/v1/assistant/config', () => {
        configPosts += 1;

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToolsView, { props: { subRoute: 'integrations', embedded: true } });

    const mcpField = await screen.findByLabelText('External stdio / HTTP MCP Servers (JSON)');
    await fireEvent.input(mcpField, { target: { value: '{bad json' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }));

    await screen.findByText('Invalid MCP servers JSON');
    expect(configPosts).toBe(0);

    const saveConfigPromise = mockPostJson('/v1/assistant/config', { ok: true });
    await fireEvent.input(mcpField, {
      target: { value: '[{"name":"linear","transport":"stdio","enabled":true}]' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }));

    const savedCfgReq = await saveConfigPromise;
    expect(savedCfgReq.mcp_servers).toEqual([
      { name: 'linear', transport: 'stdio', enabled: true },
    ]);
    await screen.findByText('MCP integrations and credentials saved.');

    await fireEvent.click(screen.getByRole('tab', { name: 'Sandbox & Host' }));
    await screen.findByText('OS User Space & Native Seatbelt Code Mode');
  });
});
