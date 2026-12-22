import { isNumber } from '../decode';
import { formatDuration, relTime } from '../format';
import type { AgentSession } from '../types';

/**
 * Format the latest activity/status preview string for an agent session.
 */
export function formatSessionLatestText(item: Partial<AgentSession> | null | undefined) {
  if (!item) {
    return '';
  }

  const pa = item.pending_action;

  if (pa && (pa.tool || pa.detail)) {
    const tool = pa.tool ? `${pa.tool}: ` : '';

    return `${tool}${pa.detail || ''}`.trim();
  }

  const lp = item.live_progress;

  if (lp && (lp.phase || lp.recent_text || lp.last_error)) {
    return (lp.last_error || lp.phase || lp.recent_text || '').trim();
  }

  if (item.last_assistant) {
    return item.last_assistant.trim();
  }

  return (item.summary || '').trim();
}

/**
 * Format an immediate chat prompt referencing a Fleet session for Ask in Chat.
 */
export function formatAskInChatPrompt(session: Partial<AgentSession> | null | undefined) {
  const s = session || {};
  const label = s.name || s.title || s.session_id || 'session';
  const target = s.device && s.name ? `${s.device}/${s.name}` : s.session_id || label;
  const repoPart = s.repo ? ` in ${s.repo}${s.branch ? `@${s.branch}` : ''}` : '';
  const latest = formatSessionLatestText(s);
  const tail = latest ? ` Latest: ${latest.slice(0, 180)}` : '';

  return `Check Fleet session ${target} (${s.harness || 'agent'}:${s.backend || 'rex'}, state=${s.state || 'unknown'}${repoPart}, id=${s.session_id || ''}).${tail}`;
}

/**
 * Map a session record to its drawer status dot CSS class.
 */
export function sessionStatusDotClass(s: Partial<AgentSession> | null | undefined) {
  if (!s?.live || s.state === 'closed' || s.state === 'exited') {
    return 'topic-dot topic-dot-archived';
  }

  if (s.state === 'waiting_permission' || s.state === 'waiting_question') {
    return 'topic-dot topic-dot-needs';
  }

  if (s.state === 'working' || s.state === 'waiting_process') {
    return 'topic-dot topic-dot-running';
  }

  return 'topic-dot topic-dot-open';
}

/**
 * Format compact age/waiting duration string for a session card.
 */
export function sessionMetaAgeText(
  s: Partial<AgentSession> | null | undefined,
  nowMs: number = Date.now()
) {
  const isWait = Boolean(s && (s.state === 'waiting_permission' || s.state === 'waiting_question'));

  const secs =
    isWait && s && isNumber(s.waiting_seconds) ? s.waiting_seconds : s?.state_age_seconds;

  if (isNumber(secs) && secs > 0) {
    return formatDuration(secs);
  }

  return relTime(s?.updated_at, nowMs);
}
