import type { JsonValue } from '../decode';

export type PermissionsTabId = 'events' | 'acls' | 'boundary';

export type ObservedFilterMode = 'all' | 'untrusted' | 'trusted';

export type EventTrustLevel = 'trusted' | 'untrusted';

export interface EventTrustRule {
  source?: string;
  type?: string;
  actor?: string;
  trust?: string;
  note?: string;
}

export interface EventTrustSuggestion {
  source?: string;
  type?: string;
  actor?: string;
  suggested_trust?: string;
  recommended_trust?: string;
  trust?: string;
  reason?: string;
  confidence?: number;
}

export interface ObservedEventCategory {
  source?: string;
  type?: string;
  sample_actor?: string;
  sample_title?: string;
  rule_source?: string;
  count?: number;
  trusted?: boolean;
  trust?: string;
}

export interface PathACLStatus {
  path: string;
  mode?: string;
  reason?: string;
  entries?: JsonValue[];
  error?: string;
}

export interface DomainGrantRecord {
  channel_id?: string;
  topic_id?: string;
  domain?: string;
  mode?: string;
  purpose?: string;
  expires_at?: string;
}

export interface HITLScoreFactor {
  key: string;
  label: string;
  delta: number;
  reason: string;
}

export interface HITLScorecard {
  score: number;
  band: string;
  auto_min: number;
  ask_below: number;
  factors?: HITLScoreFactor[];
}

export interface HITLScorecardConfig {
  auto_min?: number;
  ask_below?: number;
  allow_scored_host_auto?: boolean;
}

export interface PermissionsData {
  assistant_user?: string;
  untrusted_allow_network?: boolean;
  owner_host_exec?: boolean;
  observed_events?: ObservedEventCategory[];
  owner_policy?: {
    event_trust?: EventTrustRule[];
  };
  path_statuses?: PathACLStatus[];
  active_grants?: DomainGrantRecord[];
  hitl_scorecard?: HITLScorecardConfig;
}

export interface PermissionsHandlers {
  onClose?: () => void;
  onError?: (cause: unknown) => void;
  onToggleUntrustedNetwork?: (allow: boolean) => Promise<void> | void;
  onToggleOwnerHostExec?: (allow: boolean) => Promise<void> | void;
  onUpdateScorecard?: (cfg: HITLScorecardConfig) => Promise<void> | void;
  onSuggestEventTrust?: () => Promise<{ suggestions?: EventTrustSuggestion[] }>;
  onUpsertEventTrust?: (rule: Required<EventTrustRule>) => Promise<void> | void;
  onApplyEventTrustBatch?: (rules: Required<EventTrustRule>[]) => Promise<void> | void;
  onDeleteEventTrust?: (rule: EventTrustRule) => Promise<void> | void;
  onGrantPathACL?: (req: { path: string; mode: string; reason: string }) => Promise<void> | void;
  onRevokePathACL?: (path: string) => Promise<void> | void;
  onRevokeGrant?: (grant: DomainGrantRecord) => Promise<void> | void;
}

export function suggestionTrust(s: EventTrustSuggestion | null | undefined) {
  return (s?.suggested_trust || s?.recommended_trust || s?.trust || 'untrusted').toLowerCase();
}

export function suggestionKey(s: EventTrustSuggestion | null | undefined) {
  return `${(s?.source || '').toLowerCase()}\0${(s?.type || '*').toLowerCase()}\0${(s?.actor || '').toLowerCase()}`;
}

export function toTrustRulePayload(
  s: EventTrustSuggestion | null | undefined,
  fallbackNote = 'jev suggestion'
) {
  return {
    source: s?.source || '',
    type: s?.type || '',
    actor: s?.actor || '',
    trust: suggestionTrust(s),
    note: s?.reason || fallbackNote,
  } satisfies Required<EventTrustRule>;
}

export function isObservedEventTrusted(ev: ObservedEventCategory | null | undefined) {
  return Boolean(ev && (ev.trusted === true || ev.trust === 'trusted'));
}

export function countObservedTrust(observed: readonly ObservedEventCategory[] = []) {
  let trustedCount = 0;
  let untrustedCount = 0;

  for (const ev of observed) {
    if (isObservedEventTrusted(ev)) {
      trustedCount += 1;
    } else {
      untrustedCount += 1;
    }
  }

  return { trustedCount, untrustedCount };
}

export function filterObservedEvents(
  observed: readonly ObservedEventCategory[] = [],
  filterMode: ObservedFilterMode = 'all',
  searchQuery = ''
) {
  const q = searchQuery.trim().toLowerCase();

  return observed.filter((ev) => {
    const trusted = isObservedEventTrusted(ev);

    if (filterMode === 'trusted' && !trusted) {
      return false;
    }

    if (filterMode === 'untrusted' && trusted) {
      return false;
    }

    if (q) {
      const hay = [ev.source, ev.type, ev.sample_actor, ev.sample_title, ev.rule_source]
        .filter(Boolean)
        .join(' ')
        .toLowerCase();

      if (!hay.includes(q)) {
        return false;
      }
    }

    return true;
  });
}

export function removeAppliedSuggestions(
  suggestions: readonly EventTrustSuggestion[] | null | undefined,
  appliedList: readonly EventTrustSuggestion[]
) {
  if (!suggestions) {
    return null;
  }

  const done = new Set(appliedList.map((item) => suggestionKey(item)));
  const rem = suggestions.filter((s) => !done.has(suggestionKey(s)));

  return rem.length > 0 ? rem : null;
}
