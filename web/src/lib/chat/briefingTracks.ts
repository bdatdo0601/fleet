import { api } from '../api';
import {
  getBooleanProp,
  getNumberProp,
  getStringProp,
  isBoolean,
  isJsonObject,
  isNumber,
  type JsonObject,
  type JsonValue,
} from '../decode';
import { readExternalLinksProp } from '../externalLinks';
import type {
  BriefingLinkSuggestion,
  BriefingTrack,
  CorrelationRule,
  CorrelationRuleTestResponse,
  GroupingCalibrationSummary,
} from '../triageTypes';
import type { BadgeVariant } from '../types';
import { decodeStringArray } from './briefingPriority';

export interface MergeTargetOption {
  id: string;
  title: string;
  groupLabel: string;
}

export function decodeBriefingTracks(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    return [] satisfies BriefingTrack[];
  }

  return raw.filter(isJsonObject).map(
    (t) =>
      ({
        id: getStringProp(t, 'id'),
        briefing_id: getStringProp(t, 'briefing_id'),
        trace_key: getStringProp(t, 'trace_key'),
        kind: getStringProp(t, 'kind', 'other'),
        kind_label: getStringProp(t, 'kind_label') || undefined,
        label: getStringProp(t, 'label'),
        status: getStringProp(t, 'status', 'active'),
        status_line: getStringProp(t, 'status_line') || undefined,
        session_id: getStringProp(t, 'session_id') || undefined,
        repo: getStringProp(t, 'repo') || undefined,
        branch: getStringProp(t, 'branch') || undefined,
        trusted: isBoolean(t.trusted) ? getBooleanProp(t, 'trusted', true) : undefined,
        link_source: getStringProp(t, 'link_source', 'deterministic'),
        link_confidence: isNumber(t.link_confidence)
          ? getNumberProp(t, 'link_confidence')
          : undefined,
        external_links: readExternalLinksProp(t, 'external_links'),
        digest_count: isNumber(t.digest_count) ? getNumberProp(t, 'digest_count') : undefined,
        entity_keys: decodeStringArray(t.entity_keys),
        created_at: getStringProp(t, 'created_at'),
        updated_at: getStringProp(t, 'updated_at'),
      }) satisfies BriefingTrack
  );
}

export function decodeBriefingLinkSuggestions(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    return [] satisfies BriefingLinkSuggestion[];
  }

  return raw.filter(isJsonObject).map(
    (s) =>
      ({
        id: getStringProp(s, 'id'),
        source_briefing_id: getStringProp(s, 'source_briefing_id'),
        target_briefing_id: getStringProp(s, 'target_briefing_id'),
        source_track_id: getStringProp(s, 'source_track_id') || undefined,
        confidence: getNumberProp(s, 'confidence'),
        reason: getStringProp(s, 'reason') || undefined,
        status: getStringProp(s, 'status', 'pending'),
        target_headline: getStringProp(s, 'target_headline') || undefined,
        target_group_label: getStringProp(s, 'target_group_label') || undefined,
        created_at: getStringProp(s, 'created_at'),
        updated_at: getStringProp(s, 'updated_at'),
      }) satisfies BriefingLinkSuggestion
  );
}

export function decodeBriefingTrackExtras(raw: JsonObject) {
  const tracks = decodeBriefingTracks(raw.tracks);
  const suggestedLinks = decodeBriefingLinkSuggestions(raw.suggested_links);
  const entityKeys = decodeStringArray(raw.entity_keys);

  return {
    tracks: tracks.length > 0 ? tracks : undefined,
    suggested_links: suggestedLinks.length > 0 ? suggestedLinks : undefined,
    entity_keys: entityKeys.length > 0 ? entityKeys : undefined,
  };
}

export function resolveTrackBadgeLabel(track: Pick<BriefingTrack, 'kind' | 'kind_label'>) {
  const custom = track.kind_label?.trim();

  return custom || trackKindBadgeLabel(track.kind);
}

export function trackKindBadgeLabel(kind: string) {
  switch (kind.trim().toLowerCase()) {
    case 'agent':
      return 'Session';
    case 'pr':
      return 'PR';
    case 'ci':
      return 'CI';
    case 'release':
      return 'Release';
    case 'slack':
      return 'Slack';
    case 'mail':
      return 'Mail';
    case 'calendar':
      return 'Cal';
    case 'rss':
      return 'RSS';
    case 'vault':
      return 'Vault';
    case 'incident':
      return 'Incident';
    default:
      return kind ? kind.toUpperCase() : 'Track';
  }
}

export function trackStatusVariant(status: string) {
  switch (status.trim().toLowerCase()) {
    case 'active':
      return 'info' satisfies BadgeVariant;
    case 'waiting':
      return 'warn' satisfies BadgeVariant;
    case 'blocked':
    case 'failed':
      return 'danger' satisfies BadgeVariant;
    case 'done':
      return 'ok' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

export function trackStatusDotClass(status: string) {
  switch (status.trim().toLowerCase()) {
    case 'active':
      return 'bg-info-text';
    case 'waiting':
      return 'bg-warn-text';
    case 'blocked':
    case 'failed':
      return 'bg-danger-text';
    case 'done':
      return 'bg-ok-text';
    default:
      return 'bg-text-soft';
  }
}

export function formatCollapsedTrackPill(track: BriefingTrack) {
  const kindLabel = resolveTrackBadgeLabel(track);
  const rawLabel = (track.label || kindLabel).trim();
  const shortLabel = rawLabel.length > 26 ? `${rawLabel.slice(0, 25)}…` : rawLabel;
  const st = track.status.trim().toLowerCase();

  return st && st !== 'active' ? `${shortLabel} · ${st}` : shortLabel;
}

export function formatTrackProvenance(track: BriefingTrack) {
  const src = track.link_source || 'deterministic';

  if (track.link_confidence !== undefined && track.link_confidence > 0) {
    return `${src} (${Math.round(track.link_confidence * 100)}%)`;
  }

  return src;
}

export function mergeBriefings(targetId: string, sourceId: string, reason = '') {
  return api<{ ok: boolean; merged_from?: string }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(targetId)}/merge`,
    { source_id: sourceId, reason }
  );
}

export function splitBriefingTrack(briefingId: string, trackId: string, reason = '') {
  return api<{ ok: boolean }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/tracks/${encodeURIComponent(trackId)}/split`,
    { reason }
  );
}

export function acceptBriefingLinkSuggestion(briefingId: string, sugId: string) {
  return api<{ ok: boolean }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/suggestions/${encodeURIComponent(sugId)}/accept`,
    {}
  );
}

export function dismissBriefingLinkSuggestion(briefingId: string, sugId: string) {
  return api<{ ok: boolean }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/suggestions/${encodeURIComponent(sugId)}/dismiss`,
    {}
  );
}

export function fetchCorrelationRules() {
  return api<{ rules: CorrelationRule[] }>('GET', '/v1/assistant/triage/correlation-rules');
}

export function createCorrelationRule(rule: Partial<CorrelationRule>) {
  return api<{ ok: boolean; rule: CorrelationRule }>(
    'POST',
    '/v1/assistant/triage/correlation-rules',
    rule
  );
}

export function updateCorrelationRule(id: string, rule: Partial<CorrelationRule>) {
  return api<{ ok: boolean; rule: CorrelationRule }>(
    'PUT',
    `/v1/assistant/triage/correlation-rules/${encodeURIComponent(id)}`,
    rule
  );
}

export function deleteCorrelationRule(id: string) {
  return api<{ ok: boolean }>(
    'DELETE',
    `/v1/assistant/triage/correlation-rules/${encodeURIComponent(id)}`
  );
}

export function simulateCorrelationRule(rule: Partial<CorrelationRule>, limit = 50) {
  return api<CorrelationRuleTestResponse>(
    'POST',
    '/v1/assistant/triage/correlation-rules/simulate',
    { rule, limit }
  );
}

export function fetchGroupingFeedback(limit = 100) {
  return api<GroupingCalibrationSummary>(
    'GET',
    `/v1/assistant/triage/grouping/feedback?limit=${encodeURIComponent(String(limit))}`
  );
}
