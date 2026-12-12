import { isHostOrWebOnlyApproval } from './chat/messages';
import { getArrayProp, getStringProp, isJsonObject, parseJsonObject } from './decode';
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

interface ElicitationOption {
  value: string;
  label: string;
}

const DEFAULT_ELICITATION_OPTIONS: ElicitationOption[] = [
  { value: 'ALLOW_ONCE', label: 'Allow once' },
  { value: 'DENY_ONCE', label: "Don't allow" },
];

function parseElicitationOptions(argsJson?: string) {
  try {
    const parsed = parseJsonObject(argsJson || '{}');
    const rawOpts = getArrayProp(parsed, 'options');
    const out: ElicitationOption[] = [];

    for (const item of rawOpts) {
      if (isJsonObject(item)) {
        out.push({
          value: getStringProp(item, 'value').trim(),
          label: getStringProp(item, 'label'),
        });
      }
    }

    if (out.length > 0) {
      return out;
    }
  } catch {
    return DEFAULT_ELICITATION_OPTIONS;
  }

  return DEFAULT_ELICITATION_OPTIONS;
}

function buildElicitationActions(argsJson?: string) {
  const opts = parseElicitationOptions(argsJson);
  let allowPrimaryUsed = false;

  return opts.map((opt) => {
    const isDeny = /^DENY_/i.test(opt.value);
    let className = 'btn btn-sm';

    if (isDeny) {
      className = 'btn btn-sm btn-danger';
    } else if (opt.value === 'ALLOW_ONCE' || !allowPrimaryUsed) {
      className = 'btn btn-sm btn-primary';
      allowPrimaryUsed = true;
    }

    return {
      label: opt.label || opt.value || 'Confirm',
      className,
      decision: isDeny ? 'deny' : 'approve',
      scope: opt.value,
    } satisfies ApprovalCardAction;
  });
}

function isOnceOnlyApproval(apr: ApprovalRecord | null | undefined) {
  if (!apr) {
    return false;
  }

  return isHostOrWebOnlyApproval(apr) || Boolean(apr.untrusted_turn);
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

export function buildApprovalCardActions(apr?: ApprovalRecord | null) {
  const toolName = apr?.tool_name || '';

  if (toolName === 'mcp_elicitation') {
    const actions: ApprovalCardAction[] = buildElicitationActions(apr?.args_json);

    return actions;
  }

  if (toolName === 'frontier_escalation') {
    const actions: ApprovalCardAction[] = [
      {
        label: 'Approve (topic)',
        className: 'btn btn-sm btn-primary',
        decision: 'approve',
        scope: 'topic',
      },
      { label: 'Once', className: 'btn btn-sm', decision: 'approve', scope: 'once' },
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ];

    return actions;
  }

  if (apr?.risk_level === 'hitl_policy') {
    const actions: ApprovalCardAction[] = [
      { label: 'Confirm', className: 'btn btn-sm btn-primary', decision: 'approve', scope: 'once' },
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ];

    return actions;
  }

  if (isOnceOnlyApproval(apr)) {
    const actions: ApprovalCardAction[] = [
      {
        label: 'Approve once',
        className: 'btn btn-sm btn-primary',
        decision: 'approve',
        scope: 'once',
      },
      ...buildUntrustedEventTrustActions(apr),
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ];

    return actions;
  }

  const dom = apr?.domain || '';

  const actions: ApprovalCardAction[] = [
    { label: 'Approve', className: 'btn btn-sm btn-primary', decision: 'approve', scope: 'once' },
    {
      label: dom ? `Allow ${dom} (30m)` : 'Allow for 30 minutes',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'ttl_30m',
    },
  ];

  if (apr?.topic_id) {
    actions.push({
      label: dom ? `Allow ${dom} (topic)` : 'Allow for topic',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'topic',
    });
  }

  actions.push(
    {
      label: dom ? `Allow ${dom} (session)` : 'Allow for session',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'session',
    },
    { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' }
  );

  return actions;
}
