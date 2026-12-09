// oxlint-disable landmines/colocated-tests -- test targets src/views/InboxView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { getStringProp } from '../lib/decode';
import { openInboxModal } from '../lib/openInboxModal';
import { appStore } from '../lib/stores/app.svelte';
import type {
  ApprovalRecord,
  AttentionFeed,
  ChatTopic,
  DigestItem,
  MuteRule,
  NotifyJob,
} from '../lib/types';
import { createJsonSignal, setupFleetTestServer, testServer } from '../test-server.test-utils';
import InboxView from './InboxView.svelte';

setupFleetTestServer();

afterEach(() => {
  appStore.closeModal(false);

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }

  cleanup();
  window.location.hash = '';
  localStorage.clear();
});

function buildAttentionResponse(feed: AttentionFeed) {
  return HttpResponse.json({
    agents: feed.agents ?? [],
    topics: feed.topics ?? [],
    approvals: feed.approvals ?? [],
    digest: feed.digest ?? [],
    mutes: feed.mutes ?? [],
    notify_jobs: feed.notify_jobs ?? [],
    retired_notify_jobs: feed.retired_notify_jobs ?? [],
    counts: feed.counts ?? {
      total:
        (feed.agents?.length ?? 0) + (feed.topics?.length ?? 0) + (feed.approvals?.length ?? 0),
      waiting_agents: 0,
      idle_agents: 0,
      topics: feed.topics?.length ?? 0,
      approvals: feed.approvals?.length ?? 0,
      unread_digest: feed.digest?.length ?? 0,
    },
  });
}

describe('InboxView integration', () => {
  it('renders unified attention stream and filters across All, Approvals, Sessions, Action Items, Digest, Mutes, and Notify Jobs tabs', async () => {
    const nowIso = new Date().toISOString();

    const feed: AttentionFeed = {
      approvals: [
        {
          id: 'apr-unified-1',
          channel_id: 'general',
          topic_id: 'top-1',
          tool_name: 'slack_post',
          summary: 'Post release note to #deployments',
          domain: 'slack.com',
          created_at: nowIso,
        },
      ],
      agents: [
        {
          session_id: 'sess-wait-1',
          name: 'claude-deployer',
          harness: 'claude',
          device: 'macbook',
          repo: 'fleet',
          branch: 'main',
          state: 'waiting_permission',
          waiting_seconds: 95,
          pending_action: {
            action_id: 'act-1',
            tool: 'Bash',
            detail: 'kubectl apply -f prod.yaml',
          },
          effective_capabilities: {
            remote_approve: { ok: true },
          },
        },
        {
          session_id: 'sess-idle-1',
          name: 'codex-reviewer',
          harness: 'codex',
          device: 'linux-box',
          repo: 'api',
          state: 'idle',
          last_assistant: 'Ready for follow-up review',
          updated_at: nowIso,
        },
      ],
      topics: [
        {
          topic_id: 'top-1',
          channel_id: 'ops',
          title: 'Investigate API latency spike',
          summary: 'P99 exceeded 800ms on eu-west',
          source: 'infra',
          can_mute: true,
          mute_label: 'Mute alert',
          updated_at: nowIso,
        },
      ],
      digest: [
        {
          id: 'dig-1',
          title: 'Nightly CI Summary',
          summary: '3 workflows completed with 1 flake',
          category: 'github',
          source: 'github',
          target_channel: 'work',
          event_count: 3,
          bullets: ['unit-tests passed', 'e2e-suite retried once'],
          updated_at: nowIso,
        },
      ],
      mutes: [
        {
          id: 'mute-1',
          pattern: 'dependabot/*',
          reason: 'Noisy dependency bumps',
          scope: 'global',
        },
      ],
      notify_jobs: [
        {
          id: 'job-1',
          title: 'Prod Error Watch',
          description: 'Ping on 5xx spikes',
          mode: 'event',
          routing_action: 'notify',
          channel_id: 'ops',
          trigger_count: 2,
        },
      ],
      retired_notify_jobs: [],
      counts: {
        total: 4,
        waiting_agents: 1,
        idle_agents: 1,
        topics: 1,
        approvals: 1,
        unread_digest: 1,
      },
    };

    testServer.use(http.get('/v1/assistant/attention', () => buildAttentionResponse(feed)));

    render(ToastContainer);
    render(ModalHost);
    render(InboxView, { props: { initialTab: 'all' } });

    await screen.findByText('Post release note to #deployments');
    expect(screen.getByText('Approvals (1)')).toBeTruthy();
    expect(screen.getByText('Live Sessions (2)')).toBeTruthy();
    expect(screen.getByText('claude-deployer')).toBeTruthy();
    expect(screen.getByText('Bash: kubectl apply -f prod.yaml')).toBeTruthy();
    expect(screen.getByText('codex-reviewer')).toBeTruthy();
    expect(screen.getByText('Action Items (1)')).toBeTruthy();
    expect(screen.getByText('Investigate API latency spike')).toBeTruthy();
    expect(screen.getByText('Digest (1)')).toBeTruthy();
    expect(screen.getByText('Nightly CI Summary')).toBeTruthy();
    expect(screen.getByText('e2e-suite retried once')).toBeTruthy();
    expect(screen.getByText('Active Mutes (1)')).toBeTruthy();
    expect(screen.getByText('pattern:dependabot/*')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /^Approvals/ }));
    expect(screen.getByText('Post release note to #deployments')).toBeTruthy();
    expect(screen.queryByText('claude-deployer')).toBeNull();
    expect(screen.queryByText('Investigate API latency spike')).toBeNull();
    expect(screen.queryByText('Nightly CI Summary')).toBeNull();
    expect(screen.queryByText('pattern:dependabot/*')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^Sessions/ }));
    expect(screen.getByText('claude-deployer')).toBeTruthy();
    expect(screen.getByText('codex-reviewer')).toBeTruthy();
    expect(screen.queryByText('Post release note to #deployments')).toBeNull();
    expect(screen.queryByText('Investigate API latency spike')).toBeNull();
    expect(screen.queryByText('Nightly CI Summary')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^Action Items/ }));
    expect(screen.getByText('Investigate API latency spike')).toBeTruthy();
    expect(screen.queryByText('Post release note to #deployments')).toBeNull();
    expect(screen.queryByText('claude-deployer')).toBeNull();
    expect(screen.queryByText('Nightly CI Summary')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^Digest/ }));
    expect(screen.getByText('Nightly CI Summary')).toBeTruthy();
    expect(screen.queryByText('Post release note to #deployments')).toBeNull();
    expect(screen.queryByText('claude-deployer')).toBeNull();
    expect(screen.queryByText('Investigate API latency spike')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^Mutes/ }));
    expect(screen.getByText('pattern:dependabot/*')).toBeTruthy();
    expect(screen.queryByText('Post release note to #deployments')).toBeNull();
    expect(screen.queryByText('Nightly CI Summary')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^Notify Jobs/ }));
    expect(screen.getByText('Prod Error Watch')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /^All/ }));
    expect(screen.getByText('Post release note to #deployments')).toBeTruthy();
    expect(screen.getByText('Nightly CI Summary')).toBeTruthy();
  });

  it('handles approval Approve, Deny, and 409 conflict auto-dismiss with toasts', async () => {
    const nowIso = new Date().toISOString();

    let currentApprovals: ApprovalRecord[] = [
      {
        id: 'apr-approve',
        channel_id: 'general',
        tool_name: 'slack_post',
        summary: 'Approve deployment announcement',
        created_at: nowIso,
      },
      {
        id: 'apr-deny',
        channel_id: 'ops',
        tool_name: 'host_exec',
        summary: 'Run disk cleanup command',
        created_at: nowIso,
      },
      {
        id: 'apr-conflict',
        channel_id: 'general',
        tool_name: 'mcp_call',
        summary: 'Stale approval already decided elsewhere',
        created_at: nowIso,
      },
    ];

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        buildAttentionResponse({
          approvals: currentApprovals,
        })
      )
    );

    const approveSignal = createJsonSignal();
    const denySignal = createJsonSignal();
    const conflictSignal = createJsonSignal();

    testServer.use(
      http.post('/v1/assistant/approvals/apr-approve/decide', async ({ request }) => {
        await approveSignal.record(request);
        currentApprovals = currentApprovals.filter((a) => a.id !== 'apr-approve');

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/assistant/approvals/apr-deny/decide', async ({ request }) => {
        await denySignal.record(request);
        currentApprovals = currentApprovals.filter((a) => a.id !== 'apr-deny');

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/assistant/approvals/apr-conflict/decide', async ({ request }) => {
        await conflictSignal.record(request);

        return HttpResponse.json({ error: 'already_decided' }, { status: 409 });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(InboxView, { props: { initialTab: 'all' } });

    const approveCard = (await screen.findByText('Approve deployment announcement')).closest(
      'article'
    );

    expect(approveCard).toBeInstanceOf(HTMLElement);

    if (approveCard instanceof HTMLElement) {
      await fireEvent.click(within(approveCard).getByRole('button', { name: 'Approve' }));
    }

    const approveBody = await approveSignal.promise;
    expect(approveBody).toEqual({ decision: 'approve', scope: 'once' });
    await screen.findByText('Approved');
    await waitFor(() => {
      expect(screen.queryByText('Approve deployment announcement')).toBeNull();
    });

    const denyCard = screen.getByText('Run disk cleanup command').closest('article');
    expect(denyCard).toBeInstanceOf(HTMLElement);

    if (denyCard instanceof HTMLElement) {
      await fireEvent.click(within(denyCard).getByRole('button', { name: 'Deny' }));
    }

    const denyBody = await denySignal.promise;
    expect(denyBody).toEqual({ decision: 'deny', scope: '' });
    await screen.findByText('Denied');
    await waitFor(() => {
      expect(screen.queryByText('Run disk cleanup command')).toBeNull();
    });

    const conflictCard = screen
      .getByText('Stale approval already decided elsewhere')
      .closest('article');

    expect(conflictCard).toBeInstanceOf(HTMLElement);

    if (conflictCard instanceof HTMLElement) {
      await fireEvent.click(within(conflictCard).getByRole('button', { name: 'Approve' }));
    }

    await conflictSignal.promise;
    await screen.findByText('Approval already decided');
    await waitFor(() => {
      expect(screen.queryByText('Stale approval already decided elsewhere')).toBeNull();
    });
  });

  it('handles digest Escalate, Digest Dismiss, topic mute creation, and mute Unmute', async () => {
    const nowIso = new Date().toISOString();
    const navigatedHashes: string[] = [];

    let topics: ChatTopic[] = [
      {
        topic_id: 'top-noise',
        channel_id: 'ops',
        title: 'Noisy Disk Alert',
        summary: 'Disk at 81%',
        source: 'infra',
        can_mute: true,
        mute_label: 'Mute disk alerts',
        updated_at: nowIso,
      },
    ];

    let digest: DigestItem[] = [
      {
        id: 'dig-esc',
        title: 'GitHub PR Backlog',
        summary: '4 PRs waiting for review',
        source: 'github',
        target_channel: 'work',
        bullets: ['PR #101 ready'],
        updated_at: nowIso,
      },
      {
        id: 'dig-dis',
        title: 'Cron Health Digest',
        summary: 'All backups succeeded',
        source: 'infra',
        updated_at: nowIso,
      },
    ];

    let mutes: MuteRule[] = [];

    const muteTopicSignal = createJsonSignal();
    const unmuteSignal = createJsonSignal();
    const escalateSignal = createJsonSignal();
    const dismissSignal = createJsonSignal();

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        buildAttentionResponse({
          topics,
          digest,
          mutes,
        })
      ),
      http.post('/v1/assistant/attention/topics/top-noise/action', async ({ request }) => {
        await muteTopicSignal.record(request);
        topics = [];
        mutes = [
          {
            id: 'mute-disk',
            pattern: 'disk/*',
            subject: 'Noisy Disk Alert',
            reason: 'Muted from inbox',
          },
        ];

        return HttpResponse.json({ ok: true });
      }),
      http.delete('/v1/assistant/mutes/mute-disk', async ({ request }) => {
        await unmuteSignal.record(request);
        mutes = [];

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/assistant/digest/dig-esc/escalate', async ({ request }) => {
        await escalateSignal.record(request);
        digest = digest.filter((d) => d.id !== 'dig-esc');

        return HttpResponse.json({ channel_id: 'general', topic_id: 'top-escalated' });
      }),
      http.post('/v1/assistant/digest/dig-dis/dismiss', async ({ request }) => {
        await dismissSignal.record(request);
        digest = digest.filter((d) => d.id !== 'dig-dis');

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(InboxView, {
      props: {
        initialTab: 'all',
        ctx: {
          navigate: (hash: string) => {
            navigatedHashes.push(hash);
          },
        },
      },
    });

    await screen.findByText('Noisy Disk Alert');
    await fireEvent.click(screen.getByRole('button', { name: 'Mute disk alerts' }));

    const muteReq = await muteTopicSignal.promise;
    expect(muteReq).toEqual({ action: 'mute', hours: 0 });
    await screen.findByText('Active Mutes (1)');
    expect(screen.queryByText('Noisy Disk Alert')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'Unmute' }));
    await unmuteSignal.promise;
    await screen.findByText('Mute removed');
    await waitFor(() => {
      expect(screen.queryByText('Active Mutes (1)')).toBeNull();
    });

    const escalateCard = screen.getByText('GitHub PR Backlog').closest('article');
    expect(escalateCard).toBeInstanceOf(HTMLElement);

    if (escalateCard instanceof HTMLElement) {
      await fireEvent.click(within(escalateCard).getByRole('button', { name: 'Escalate' }));
      await fireEvent.change(within(escalateCard).getByLabelText('Target channel'), {
        target: { value: 'general' },
      });
      await fireEvent.input(
        within(escalateCard).getByPlaceholderText(/Optional prompt\/instructions/),
        {
          target: { value: 'Please triage PR #101' },
        }
      );
      await fireEvent.click(
        within(escalateCard).getByRole('button', { name: 'Send to Assistant' })
      );
    }

    const escalateReq = await escalateSignal.promise;
    expect(escalateReq).toEqual({
      channel_id: 'general',
      note: 'Please triage PR #101',
    });
    await screen.findByText('Escalated to #general');
    await waitFor(() => {
      expect(screen.queryByText('GitHub PR Backlog')).toBeNull();
    });
    expect(navigatedHashes).toEqual(['#chat/general?topic=top-escalated']);

    const dismissCard = screen.getByText('Cron Health Digest').closest('article');
    expect(dismissCard).toBeInstanceOf(HTMLElement);

    if (dismissCard instanceof HTMLElement) {
      await fireEvent.click(within(dismissCard).getByRole('button', { name: 'Dismiss' }));
    }

    await dismissSignal.promise;
    await screen.findByText('Dismissed digest item');
    await waitFor(() => {
      expect(screen.queryByText('Cron Health Digest')).toBeNull();
    });
  });

  it('validates, creates tiered notify jobs, and removes active or dismisses retired jobs', async () => {
    const nowIso = new Date().toISOString();

    let activeJobs: NotifyJob[] = [
      {
        id: 'job-existing',
        title: 'Existing Deploy Watch',
        description: 'Watch deploys',
        mode: 'event',
        routing_action: 'notify',
        channel_id: 'general',
        trigger_count: 1,
      },
    ];

    let retiredJobs: NotifyJob[] = [
      {
        id: 'job-retired',
        title: 'Old Release Check',
        status: 'completed',
        status_reason: 'Matched release v1.2',
        updated_at: nowIso,
      },
    ];

    const createJobSignal = createJsonSignal();
    const deleteActiveSignal = createJsonSignal();
    const deleteRetiredSignal = createJsonSignal();

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        buildAttentionResponse({
          notify_jobs: activeJobs,
          retired_notify_jobs: retiredJobs,
        })
      ),
      http.post('/v1/assistant/notify-jobs', async ({ request }) => {
        const body = await createJobSignal.record(request);
        activeJobs = [
          ...activeJobs,
          {
            id: 'job-created',
            title: getStringProp(body, 'title'),
            description: getStringProp(body, 'description'),
            mode: getStringProp(body, 'mode') || 'event',
            routing_action: getStringProp(body, 'routing_action') || 'notify',
            evaluator: getStringProp(body, 'evaluator'),
            match_query: getStringProp(body, 'match_query'),
            topic_id: getStringProp(body, 'topic_id'),
            channel_id: getStringProp(body, 'channel_id') || 'general',
            priority: getStringProp(body, 'priority') || 'normal',
            auto_complete: Boolean(body.auto_complete),
            trigger_count: 0,
          },
        ];

        return HttpResponse.json({ ok: true });
      }),
      http.delete('/v1/assistant/notify-jobs/job-existing', async ({ request }) => {
        await deleteActiveSignal.record(request);
        activeJobs = activeJobs.filter((j) => j.id !== 'job-existing');

        return HttpResponse.json({ ok: true });
      }),
      http.delete('/v1/assistant/notify-jobs/job-retired', async ({ request }) => {
        await deleteRetiredSignal.record(request);
        retiredJobs = retiredJobs.filter((j) => j.id !== 'job-retired');

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(InboxView, { props: { initialTab: 'all' } });

    await screen.findByText(
      'Inbox clear — no sessions, action items, digest updates, or approvals need your attention.'
    );
    await fireEvent.click(screen.getByRole('button', { name: /^Notify Jobs/ }));

    await screen.findByText('Notification Jobs (1)');
    await fireEvent.click(screen.getByRole('button', { name: '+ Add Notify Job' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('heading', { name: 'Add Notification Job' })).toBeTruthy();

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Create Notify Job' }));
    await screen.findByText('Title and criteria description are required');
    expect(within(dialog).getByRole('heading', { name: 'Add Notification Job' })).toBeTruthy();

    await fireEvent.input(within(dialog).getByLabelText('Job Title'), {
      target: { value: 'CI Failure Tiered Watch' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Target Channel'), {
      target: { value: 'work' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Notification Criteria / Instructions'), {
      target: { value: 'Notify when main CI fails' },
    });
    await fireEvent.change(within(dialog).getByLabelText('Mode'), {
      target: { value: 'hybrid' },
    });
    await fireEvent.change(within(dialog).getByLabelText('Routing Action'), {
      target: { value: 'wake' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Sources (comma-separated, optional)'), {
      target: { value: 'github, infra' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Topic (optional)'), {
      target: { value: 'auto' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Tier-0 Query DSL (optional)'), {
      target: { value: 'source:github event_type:check_run' },
    });
    await fireEvent.change(within(dialog).getByLabelText('Evaluator'), {
      target: { value: 'haiku' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Check Interval (minutes)'), {
      target: { value: '15' },
    });
    await fireEvent.click(
      within(dialog).getByLabelText(
        'Always send summary on every tick (instead of notify-only-on-match)'
      )
    );
    await fireEvent.input(within(dialog).getByLabelText('Debounce Window (seconds, optional)'), {
      target: { value: '45' },
    });
    await fireEvent.input(within(dialog).getByLabelText('Duration Limit (hours, optional)'), {
      target: { value: '12' },
    });
    await fireEvent.change(within(dialog).getByLabelText('Priority'), {
      target: { value: 'urgent' },
    });
    await fireEvent.click(
      within(dialog).getByLabelText(
        'Auto-complete rule after first matching trigger (one-shot watch)'
      )
    );

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Create Notify Job' }));

    const createdPayload = await createJobSignal.promise;
    expect(createdPayload).toEqual({
      title: 'CI Failure Tiered Watch',
      description: 'Notify when main CI fails',
      mode: 'hybrid',
      routing_action: 'wake',
      sources: ['github', 'infra'],
      channel_id: 'work',
      priority: 'urgent',
      indefinite: false,
      topic_id: 'auto',
      match_query: 'source:github event_type:check_run',
      evaluator: 'haiku',
      debounce_seconds: 45,
      auto_complete: true,
      interval_minutes: 15,
      always_notify: true,
      duration_hours: 12,
    });

    await screen.findByText('Created notify job "CI Failure Tiered Watch"');
    await screen.findByText('Notification Jobs (2)');
    expect(screen.getByText('CI Failure Tiered Watch')).toBeTruthy();

    const activeCard = screen.getByText('Existing Deploy Watch').closest('article');
    expect(activeCard).toBeInstanceOf(HTMLElement);

    if (activeCard instanceof HTMLElement) {
      await fireEvent.click(within(activeCard).getByRole('button', { name: 'Remove' }));
    }

    await deleteActiveSignal.promise;
    await screen.findByText('Removed "Existing Deploy Watch"');
    await waitFor(() => {
      expect(screen.queryByText('Existing Deploy Watch')).toBeNull();
    });

    await fireEvent.click(screen.getByText('Recently Auto-Retired (1)'));
    const retiredCard = screen.getByText('Old Release Check').closest('article');
    expect(retiredCard).toBeInstanceOf(HTMLElement);

    if (retiredCard instanceof HTMLElement) {
      await fireEvent.click(within(retiredCard).getByRole('button', { name: 'Dismiss' }));
    }

    await deleteRetiredSignal.promise;
    await waitFor(() => {
      expect(screen.queryByText('Old Release Check')).toBeNull();
    });
  });

  it('opens fullscreen Inbox modal via openInboxModal while preserving caller routeCleanups', async () => {
    const nowIso = new Date().toISOString();
    const navigatedHashes: string[] = [];
    let cleanupCalls = 0;

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        buildAttentionResponse({
          digest: [
            {
              id: 'dig-modal-1',
              title: 'Modal Digest Item',
              summary: 'Batched summary inside modal',
              source: 'github',
              updated_at: nowIso,
            },
          ],
        })
      )
    );

    await appStore.refresh();

    render(ModalHost);
    render(ToastContainer);

    appStore.registerRouteCleanup(() => {
      cleanupCalls += 1;
    });

    openInboxModal(
      {
        navigate: (hash: string) => {
          navigatedHashes.push(hash);
        },
      },
      { tab: 'digest' }
    );

    expect(appStore.modalOpen).toBe(true);
    expect(appStore.activeModal?.fullscreen).toBe(true);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('heading', { name: 'Attention Inbox & Digest' })).toBeTruthy();
    await within(dialog).findByText('Modal Digest Item');
    expect(
      within(dialog).getByText(
        /Triage approvals, idle sessions, action items, and digest summaries/
      )
    ).toBeTruthy();
    expect(cleanupCalls).toBe(0);

    await fireEvent.click(within(dialog).getByRole('button', { name: 'Audit Log (#events)' }));
    expect(navigatedHashes).toEqual(['#chat/events']);
    expect(appStore.modalOpen).toBe(false);
    expect(cleanupCalls).toBe(0);

    window.location.hash = '#overview';
    appStore.applyHashRoute();
    expect(cleanupCalls).toBe(1);
  });

  it('preserves attention session card DOM nodes across refreshes when only age ticks', async () => {
    let ageSeconds = 10;
    let attentionLoads = 0;

    testServer.use(
      http.get('/v1/assistant/attention', () => {
        attentionLoads += 1;

        return buildAttentionResponse({
          agents: [
            {
              session_id: 'sess-inbox-1',
              device: 'macbook',
              harness: 'claude',
              backend: 'rex',
              name: 'inbox-agent',
              repo: 'fleet',
              state: 'waiting_permission',
              live: true,
              state_age_seconds: ageSeconds,
              waiting_seconds: ageSeconds,
              summary: 'Waiting for approval',
            },
          ],
        });
      })
    );

    window.location.hash = '#inbox';
    await appStore.refresh();
    render(InboxView, { props: { initialTab: 'all' } });

    const cardBefore = (await screen.findByText('inbox-agent')).closest('article');
    expect(cardBefore).toBeTruthy();

    ageSeconds = 40;
    const prevLoads = attentionLoads;
    await fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => {
      expect(attentionLoads).toBeGreaterThan(prevLoads);
    });
    await tick();

    expect(screen.getByText('inbox-agent').closest('article')).toBe(cardBefore);
  });
});
