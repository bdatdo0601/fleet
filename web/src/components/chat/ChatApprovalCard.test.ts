import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import type { ApprovalRecord } from '../../lib/types';
import { mockPostJson, setupFleetTestServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import ChatApprovalCard from './ChatApprovalCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('ChatApprovalCard untrusted event trust options', () => {
  it('renders actor and category trust options when triggering event has an actor', async () => {
    const approval = {
      id: 'apr-untrusted-actor',
      channel_id: 'general',
      tool_name: 'mcp__github__list_issues',
      risk_level: 'external',
      summary: 'List GitHub issues',
      args_json: '{}',
      status: 'pending',
      untrusted_turn: true,
      untrusted_events: [{ source: 'plugin:slacker', type: 'slack.message', actor: 'U_ALICE' }],
    } satisfies ApprovalRecord;

    render(ToastContainer);
    render(ChatApprovalCard, { props: { approval } });

    expect(screen.getByText('untrusted event')).toBeTruthy();
    expect(
      screen.getByText(
        'Triggered by untrusted event: plugin:slacker · slack.message (actor: U_ALICE)'
      )
    ).toBeTruthy();

    const actorTrustPromise = mockPostJson('/v1/assistant/approvals/apr-untrusted-actor/decide', {
      ok: true,
    });

    await fireEvent.click(screen.getByRole('button', { name: 'More Approve once actions' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Approve & trust event (actor)' }));

    const reqBody = await actorTrustPromise;
    expect(reqBody).toEqual({
      decision: 'approve',
      scope: 'once',
      trust_event: true,
      trust_event_scope: 'actor',
    });

    await screen.findByText('Approved and trusted event — resuming');
  });

  it('renders single category trust option when triggering event has no actor', async () => {
    const approval = {
      id: 'apr-untrusted-no-actor',
      channel_id: 'general',
      tool_name: 'vault_write',
      risk_level: 'vault_write',
      summary: 'Write note from webhook',
      args_json: '{}',
      status: 'pending',
      untrusted_turn: true,
      untrusted_events: [{ source: 'github:webhook', type: 'github.issue_comment' }],
    } satisfies ApprovalRecord;

    render(ToastContainer);
    render(ChatApprovalCard, { props: { approval } });

    expect(
      screen.getByText('Triggered by untrusted event: github:webhook · github.issue_comment')
    ).toBeTruthy();

    const catTrustPromise = mockPostJson('/v1/assistant/approvals/apr-untrusted-no-actor/decide', {
      ok: true,
    });

    await fireEvent.click(screen.getByRole('button', { name: 'More Approve once actions' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Approve & trust event' }));

    const reqBody = await catTrustPromise;
    expect(reqBody).toEqual({
      decision: 'approve',
      scope: 'once',
      trust_event: true,
      trust_event_scope: 'category',
    });

    await screen.findByText('Approved and trusted event type — resuming');
  });

  it('supports trust-event checkbox on untrusted MCP elicitation cards', async () => {
    const approval = {
      id: 'apr-untrusted-elic',
      channel_id: 'general',
      tool_name: 'mcp_elicitation',
      risk_level: 'mcp_elicitation',
      summary: 'Confirm Slack post',
      args_json: JSON.stringify({
        server_name: 'slacker',
        remote_tool: 'post_message',
        title: 'Confirm Slack post',
        options: [
          { value: 'ALLOW_ONCE', label: 'Allow once' },
          { value: 'DENY_ONCE', label: "Don't allow" },
        ],
      }),
      status: 'pending',
      untrusted_turn: true,
      untrusted_events: [{ source: 'plugin:slacker', type: 'slack.message', actor: 'U_ELIC' }],
    } satisfies ApprovalRecord;

    render(ToastContainer);
    render(ChatApprovalCard, { props: { approval } });

    const checkbox = screen.getByRole('checkbox');
    await fireEvent.click(checkbox);

    const elicPromise = mockPostJson('/v1/assistant/approvals/apr-untrusted-elic/decide', {
      ok: true,
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Allow once' }));

    const reqBody = await elicPromise;
    expect(reqBody).toEqual({
      decision: 'approve',
      scope: 'ALLOW_ONCE',
      trust_event: true,
      trust_event_scope: 'actor',
    });
  });

  it('groups domain/topic/session approve scopes in the Approve split-button menu', async () => {
    const approval = {
      id: 'apr-scopes',
      channel_id: 'general',
      topic_id: 'top-1',
      tool_name: 'web_fetch',
      domain: 'example.com',
      risk_level: 'external',
      summary: 'Fetch docs from example.com',
      args_json: '{}',
      status: 'pending',
    } satisfies ApprovalRecord;

    render(ToastContainer);
    render(ChatApprovalCard, { props: { approval } });

    await fireEvent.click(screen.getByRole('button', { name: 'More Approve actions' }));

    expect(screen.getByRole('menuitem', { name: 'Allow example.com (30m)' })).toBeTruthy();
    expect(screen.getByRole('menuitem', { name: 'Allow example.com (topic)' })).toBeTruthy();
    expect(screen.getByRole('menuitem', { name: 'Allow example.com (session)' })).toBeTruthy();

    const scopePromise = mockPostJson('/v1/assistant/approvals/apr-scopes/decide', {
      ok: true,
    });

    await fireEvent.click(screen.getByRole('menuitem', { name: 'Allow example.com (30m)' }));
    expect(await scopePromise).toEqual({ decision: 'approve', scope: 'ttl_30m' });
  });

  it('formats code_exec intent, detected tool calls, and Why flagged context', () => {
    const approval = {
      id: 'apr-code-exec',
      channel_id: 'general',
      tool_name: 'code_exec',
      risk_level: 'sandbox_exec',
      summary: 'Inspect #eng thread for audit confirmation (calls: mcp.slacker.read_messages)',
      hitl_reason: 'untrusted_external_effect',
      hitl_rule: 'sandbox:sandbox_exec=ask',
      hitl_scorecard: {
        score: 18,
        band: 'ask',
        auto_min: 80,
        ask_below: 20,
        factors: [
          { key: 'actor', label: 'Untrusted actor', delta: -30, reason: 'untrusted_actor' },
          {
            key: 'lineage',
            label: 'Mapped channel/topic',
            delta: 15,
            reason: 'mapped_channel_lineage',
          },
        ],
      },
      args_json: JSON.stringify({
        lang: 'python',
        reason: 'Inspect #eng thread for audit confirmation',
        code: 'res = mcp.slacker.read_messages(channel="C123")\nRESULT = res',
      }),
      status: 'pending',
    } satisfies ApprovalRecord;

    render(ChatApprovalCard, { props: { approval } });

    expect(
      screen.getByText('Why flagged: untrusted_external_effect (sandbox:sandbox_exec=ask)')
    ).toBeTruthy();
    expect(screen.getByText('Score 18/100 · ask')).toBeTruthy();
    expect(screen.getByText('Untrusted actor -30')).toBeTruthy();
    const codeBlock = document.querySelector('pre code')?.textContent ?? '';
    expect(codeBlock).toContain('Intent: Inspect #eng thread for audit confirmation');
    expect(codeBlock).toContain('Calls: mcp.slacker.read_messages');
    expect(codeBlock).toContain('res = mcp.slacker.read_messages(channel="C123")');
  });
});
