import { api } from '../api';
import { getBooleanProp, getStringProp, isJsonObject, type JsonValue } from '../decode';
import type { AttachedSessionSummary, SessionOwnerSummary } from '../triageTypes';
import type { TopicRecord } from './topicsTone';

export async function fetchSessionOwners(signal?: AbortSignal) {
  const res = await api<{ owners?: Record<string, SessionOwnerSummary> }>(
    'GET',
    '/v1/assistant/session-owners',
    undefined,
    signal ? { signal } : undefined
  );

  return res.owners ?? {};
}

export function reopenTopic(topicId: string) {
  return api<{ ok?: boolean; topic?: TopicRecord }>(
    'POST',
    `/v1/assistant/topics/${encodeURIComponent(topicId)}/reopen`,
    {}
  );
}

export function attachSessionToTopic(topicId: string, sessionId: string, explicitWatch = false) {
  return api<{ ok?: boolean; topic_id?: string; session_id?: string }>(
    'POST',
    `/v1/assistant/topics/${encodeURIComponent(topicId)}/sessions`,
    { session_id: sessionId, explicit_watch: explicitWatch }
  );
}

export function detachSessionFromTopic(topicId: string, sessionId: string) {
  return api<{ ok?: boolean }>(
    'DELETE',
    `/v1/assistant/topics/${encodeURIComponent(topicId)}/sessions/${encodeURIComponent(sessionId)}`
  );
}

export function attachSessionToBriefing(
  briefingId: string,
  sessionId: string,
  explicitWatch = false
) {
  return api<{ ok?: boolean; briefing_id?: string; session_id?: string }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/sessions`,
    { session_id: sessionId, explicit_watch: explicitWatch }
  );
}

export function detachSessionFromBriefing(briefingId: string, sessionId: string) {
  return api<{ ok?: boolean }>(
    'DELETE',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/sessions/${encodeURIComponent(sessionId)}`
  );
}

export function createTopicForSession(
  sessionId: string,
  channel = 'general',
  title = '',
  briefingId = ''
) {
  return api<{ topic?: TopicRecord }>('POST', '/v1/assistant/topics', {
    channel,
    title,
    session_id: sessionId,
    briefing_id: briefingId,
  });
}

export function decodeAttachedSessions(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    const empty: AttachedSessionSummary[] = [];

    return empty;
  }

  return raw.filter(isJsonObject).map(
    (s) =>
      ({
        session_id: getStringProp(s, 'session_id'),
        owner_kind: getStringProp(s, 'owner_kind'),
        owner_id: getStringProp(s, 'owner_id'),
        source: getStringProp(s, 'source'),
        topic_id: getStringProp(s, 'topic_id'),
        topic_slug: getStringProp(s, 'topic_slug'),
        explicit_watch: getBooleanProp(s, 'explicit_watch'),
        attached_by: getStringProp(s, 'attached_by'),
        updated_at: getStringProp(s, 'updated_at'),
      }) satisfies AttachedSessionSummary
  );
}

export function formatShortSessionId(sessionId: string) {
  const clean = sessionId.trim();
  const slashIdx = clean.lastIndexOf('/');
  const colonIdx = clean.lastIndexOf(':');
  const splitIdx = Math.max(slashIdx, colonIdx);

  if (splitIdx >= 0 && splitIdx < clean.length - 1) {
    return clean.slice(splitIdx + 1);
  }

  return clean;
}

export function formatOwnerChipLabel(owner: SessionOwnerSummary | undefined) {
  if (!owner) {
    return 'Standalone';
  }

  if (owner.owner_kind === 'topic') {
    return owner.topic_slug ? `Topic $${owner.topic_slug}` : `Topic ${owner.owner_id}`;
  }

  if (owner.owner_kind === 'briefing') {
    return owner.briefing_headline
      ? `Briefing: ${owner.briefing_headline}`
      : `Briefing ${owner.owner_id}`;
  }

  return owner.owner_id || 'Standalone';
}
