import { isHostOrWebOnlyApproval } from './chat/messages';
import type { ApprovalRecord } from './types';

export interface ApprovalCardAction {
  label: string;
  title?: string;
  className: string;
  decision: 'approve' | 'deny';
  scope: string;
  trustEvent?: boolean;
  trustEventScope?: 'actor' | 'category';
}

export function buildApprovalDecidePayload(
  decision: 'approve' | 'deny',
  scope = '',
  trustEvent = false,
  trustEventScope?: 'actor' | 'category'
) {
  if (!trustEvent) {
    return { decision, scope };
  }

  if (trustEventScope) {
    return { decision, scope, trust_event: true, trust_event_scope: trustEventScope };
  }

  return { decision, scope, trust_event: true };
}

export function buildUntrustedEventTrustActions(apr?: ApprovalRecord | null) {
  const refs = apr?.untrusted_events ?? [];

  if (
    !apr?.untrusted_turn ||
    isHostOrWebOnlyApproval(apr) ||
    apr.risk_level === 'hitl_policy' ||
    refs.length === 0
  ) {
    return [] satisfies ApprovalCardAction[];
  }

  const hasActor = refs.some((ref) => Boolean(ref.actor?.trim()));

  if (refs.length === 1) {
    const ref = refs[0];

    if (hasActor) {
      return [
        {
          label: 'Approve & trust event (actor)',
          title: `Approve and trust ${ref.source} · ${ref.type} from ${ref.actor}`,
          className: 'btn btn-sm',
          decision: 'approve',
          scope: 'once',
          trustEvent: true,
          trustEventScope: 'actor',
        },
        {
          label: 'Approve & trust event (all actors)',
          title: `Approve and trust all ${ref.source} · ${ref.type} events`,
          className: 'btn btn-sm',
          decision: 'approve',
          scope: 'once',
          trustEvent: true,
          trustEventScope: 'category',
        },
      ] satisfies ApprovalCardAction[];
    }

    return [
      {
        label: 'Approve & trust event',
        title: `Approve and trust ${ref.source} · ${ref.type}`,
        className: 'btn btn-sm',
        decision: 'approve',
        scope: 'once',
        trustEvent: true,
        trustEventScope: 'category',
      },
    ] satisfies ApprovalCardAction[];
  }

  const n = refs.length;

  if (hasActor) {
    return [
      {
        label: `Approve & trust events (${n})`,
        title: `Approve and trust ${n} triggering events (actor-scoped where available)`,
        className: 'btn btn-sm',
        decision: 'approve',
        scope: 'once',
        trustEvent: true,
        trustEventScope: 'actor',
      },
      {
        label: `Approve & trust event types (${n})`,
        title: `Approve and trust ${n} triggering event types for all actors`,
        className: 'btn btn-sm',
        decision: 'approve',
        scope: 'once',
        trustEvent: true,
        trustEventScope: 'category',
      },
    ] satisfies ApprovalCardAction[];
  }

  return [
    {
      label: `Approve & trust events (${n})`,
      title: `Approve and trust ${n} triggering event types`,
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'once',
      trustEvent: true,
      trustEventScope: 'category',
    },
  ] satisfies ApprovalCardAction[];
}
