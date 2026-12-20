// oxlint-disable landmines/colocated-tests -- component integration test exercises BriefingTracksSection
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../../lib/stores/app.svelte';
import type { BriefingLinkSuggestion, BriefingTrack } from '../../lib/triageTypes';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import BriefingTracksSection from './BriefingTracksSection.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

const SAMPLE_TRACKS: BriefingTrack[] = [
  {
    id: 'trk-agent-1',
    briefing_id: 'br-100',
    trace_key: 'agent:sess-1',
    kind: 'agent',
    label: 'Session feature-x',
    status: 'waiting',
    status_line: 'Waiting for CI checks on PR #261',
    session_id: 'sess-1',
    repo: 'bdatdo0601/fleet',
    trusted: true,
    link_source: 'deterministic',
    link_confidence: 1,
    created_at: '2026-12-18T00:00:00Z',
    updated_at: '2026-12-18T00:05:00Z',
  },
  {
    id: 'trk-pr-1',
    briefing_id: 'br-100',
    trace_key: 'gh:pr:bdatdo0601/fleet#261',
    kind: 'pr',
    label: 'PR #261',
    status: 'active',
    status_line: '2 checks passing',
    repo: 'bdatdo0601/fleet',
    trusted: false,
    link_source: 'jev',
    link_confidence: 0.91,
    created_at: '2026-12-18T00:01:00Z',
    updated_at: '2026-12-18T00:06:00Z',
  },
];

const SAMPLE_SUGGESTIONS: BriefingLinkSuggestion[] = [
  {
    id: 'sug-1',
    source_briefing_id: 'br-100',
    target_briefing_id: 'br-200',
    source_track_id: 'trk-pr-1',
    confidence: 0.72,
    reason: 'Related Slack request',
    status: 'pending',
    target_headline: 'Deploy fix for Slack thread',
    created_at: '2026-12-18T00:02:00Z',
    updated_at: '2026-12-18T00:02:00Z',
  },
];

describe('BriefingTracksSection', () => {
  it('renders collapsed live track status pills and accepts/dismisses link suggestions', async () => {
    const called: string[] = [];
    const onChanged = vi.fn();

    testServer.use(
      http.post('*/v1/assistant/briefing/br-100/suggestions/sug-1/accept', () => {
        called.push('accept');

        return HttpResponse.json({ ok: true });
      }),
      http.post('*/v1/assistant/briefing/br-100/suggestions/sug-1/dismiss', () => {
        called.push('dismiss');

        return HttpResponse.json({ ok: true });
      })
    );

    render(BriefingTracksSection, {
      props: {
        briefingId: 'br-100',
        tracks: SAMPLE_TRACKS,
        suggestedLinks: SAMPLE_SUGGESTIONS,
        mode: 'collapsed',
        onChanged,
      },
    });

    expect(screen.getByText('Session feature-x · waiting')).toBeTruthy();
    expect(screen.getByText('PR #261')).toBeTruthy();

    await fireEvent.click(screen.getByText('Link to "Deploy fix for Slack thread" (72%)'));
    await waitFor(() => expect(called).toContain('accept'));

    await fireEvent.click(screen.getByLabelText('Dismiss link suggestion'));
    await waitFor(() => expect(called).toContain('dismiss'));
    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(2));
  });

  it('renders expanded track rows with provenance, untrusted badge, and Split action', async () => {
    let splitUrl = '';
    const onChanged = vi.fn();

    testServer.use(
      http.post('*/v1/assistant/briefing/br-100/tracks/trk-pr-1/split', ({ request }) => {
        splitUrl = request.url;

        return HttpResponse.json({ ok: true });
      })
    );

    render(BriefingTracksSection, {
      props: {
        briefingId: 'br-100',
        tracks: SAMPLE_TRACKS,
        suggestedLinks: [],
        mode: 'expanded',
        onChanged,
      },
    });

    expect(screen.getByText('Tracks (2)')).toBeTruthy();
    expect(screen.getByText('Waiting for CI checks on PR #261')).toBeTruthy();
    expect(screen.getByText('untrusted')).toBeTruthy();
    expect(screen.queryByText('jev (91%)')).toBeNull();
    expect(screen.getByTitle(/linked via jev \(91%\)/)).toBeTruthy();

    const splitButtons = screen.getAllByRole('button', { name: 'Split' });

    expect(splitButtons).toHaveLength(2);
    await fireEvent.click(splitButtons[1]);

    await waitFor(() =>
      expect(splitUrl).toContain('/v1/assistant/briefing/br-100/tracks/trk-pr-1/split')
    );
    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1));
  });

  it('hides expanded tracks section when fewer than 2 tracks exist', () => {
    render(BriefingTracksSection, {
      props: {
        briefingId: 'br-100',
        tracks: [SAMPLE_TRACKS[0]],
        suggestedLinks: [],
        mode: 'expanded',
      },
    });

    expect(screen.queryByText(/Tracks \(/)).toBeNull();
  });
});
