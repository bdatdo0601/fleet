<script lang="ts">
  import { ApiError, api } from "../../lib/api";
  import {
    buildApprovalDecidePayload,
    buildUntrustedEventTrustActions,
  } from "../../lib/approvalActions";
  import {
    approvalDecisionToast,
    formatApprovalArgs,
    formatUntrustedEventsSummary,
    parseHostExecApprovalDetails,
  } from "../../lib/chat/messages";
  import { shortModelName } from "../../lib/chat/stream";
  import {
    getArrayProp,
    getNumberProp,
    getStringProp,
    isJsonObject,
    isString,
    parseJsonObject,
    readErrorMessage,
    readJsonObject,
    readNumber,
  } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ApprovalRecord } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import HITLScorecardBadge from "../inbox/HITLScorecardBadge.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import ChatMarkdown from "./ChatMarkdown.svelte";

  interface ElicitationOption {
    value?: string;
    label?: string;
  }

  interface ElicitationArgs {
    server_name?: string;
    remote_tool?: string;
    title?: string;
    message?: string;
    options?: ElicitationOption[];
  }

  interface EscalationArgs {
    frontier_model?: string;
    fallback_model?: string;
    topic_hint?: string;
    grant_max_turns?: number;
    grant_max_cost?: number;
    daily_spend_usd?: number;
  }

  interface Props {
    approval: ApprovalRecord;
    onDecided?: () => Promise<void> | void;
    onDismiss?: (id: string) => void;
    onDecideStart?: (id: string) => void;
    onDecideCancel?: (id: string) => void;
    isDeciding?: boolean;
  }

  let {
    approval,
    onDecided = undefined,
    onDismiss = undefined,
    onDecideStart = undefined,
    onDecideCancel = undefined,
    isDeciding = false,
  }: Props = $props();

  let localDeciding = $state(false);
  let trustElicitationEvent = $state(false);
  const deciding = $derived(Boolean(isDeciding) || localDeciding);

  function safeParseJsonObject(raw: string | undefined) {
    try {
      return parseJsonObject(raw || '{}');
    } catch {
      return null;
    }
  }

  function decodeElicitationArgs(raw: string | undefined) {
    const obj = safeParseJsonObject(raw);

    if (!obj) {
      return {} satisfies ElicitationArgs;
    }

    const options: ElicitationOption[] = [];

    for (const item of getArrayProp(obj, 'options')) {
      if (isJsonObject(item)) {
        options.push({
          value: getStringProp(item, 'value'),
          label: getStringProp(item, 'label'),
        });
      }
    }

    return {
      server_name: getStringProp(obj, 'server_name'),
      remote_tool: getStringProp(obj, 'remote_tool'),
      title: getStringProp(obj, 'title'),
      message: getStringProp(obj, 'message'),
      options,
    } satisfies ElicitationArgs;
  }

  function decodeEscalationArgs(raw: string | undefined) {
    const obj = safeParseJsonObject(raw);

    if (!obj) {
      return {} satisfies EscalationArgs;
    }

    return {
      frontier_model: getStringProp(obj, 'frontier_model'),
      fallback_model: getStringProp(obj, 'fallback_model'),
      topic_hint: getStringProp(obj, 'topic_hint'),
      grant_max_turns: getNumberProp(obj, 'grant_max_turns'),
      grant_max_cost: getNumberProp(obj, 'grant_max_cost'),
      daily_spend_usd: getNumberProp(obj, 'daily_spend_usd'),
    } satisfies EscalationArgs;
  }

  const isEscalation = $derived(approval.tool_name === 'frontier_escalation');
  const isElicitation = $derived(approval.tool_name === 'mcp_elicitation');

  const statusStr = $derived(
    isString(approval.status) && approval.status ? approval.status : 'pending'
  );

  const isPending = $derived(statusStr === 'pending');

  const elicArgs = $derived<ElicitationArgs>(
    isElicitation ? decodeElicitationArgs(approval.args_json) : {}
  );

  const escArgs = $derived<EscalationArgs>(
    isEscalation ? decodeEscalationArgs(approval.args_json) : {}
  );

  const elicitationOptions = $derived.by(() => {
    const rawOpts =
      Array.isArray(elicArgs.options) && elicArgs.options.length > 0
        ? elicArgs.options
        : [
            { value: "ALLOW_ONCE", label: "Allow once" },
            { value: "DENY_ONCE", label: "Don't allow" },
          ];

    let allowPrimaryUsed = false;

    return rawOpts.map((opt) => {
      const value = String(opt?.value || "").trim();
      const label = String(opt?.label || value || "Confirm");
      const isDeny = /^DENY_/i.test(value);
      let cls = "btn btn-sm";

      if (isDeny) {
        cls = "btn btn-sm btn-danger";
      } else if (value === "ALLOW_ONCE" || !allowPrimaryUsed) {
        cls = "btn btn-sm btn-primary";
        allowPrimaryUsed = true;
      }

      return { value, label, isDeny, className: cls };
    });
  });

  const escalationMeta = $derived.by(() => {
    if (!isEscalation) {
      return "";
    }

    const parts: string[] = [];

    if (escArgs.topic_hint) {
      parts.push(`Topic: ${escArgs.topic_hint}`);
    }

    parts.push(
      `Topic grant: up to ${escArgs.grant_max_turns || 5} turns / $${Number(escArgs.grant_max_cost || 0.25).toFixed(2)}`,
    );

    if (Number(escArgs.daily_spend_usd || 0) > 0) {
      parts.push(`Today: $${Number(escArgs.daily_spend_usd).toFixed(2)}`);
    }

    return parts.join(" · ");
  });

  const shortFrontier = $derived(shortModelName(escArgs.frontier_model || "frontier"));
  const shortFallback = $derived(shortModelName(escArgs.fallback_model || "Haiku"));

  const hostInfo = $derived(
    approval.tool_name === "host_exec" ? parseHostExecApprovalDetails(approval.args_json) : null,
  );

  const hostMetaLine = $derived(
    hostInfo
      ? [
          hostInfo.tier,
          hostInfo.writable ? "writable" : "read-only",
          hostInfo.loc,
          hostInfo.purpose ? `Purpose: ${hostInfo.purpose}` : "",
          hostInfo.jevLabel ? `jev: ${hostInfo.jevLabel}` : "",
        ]
          .filter(Boolean)
          .join(" · ")
      : "",
  );

  const formattedArgs = $derived(formatApprovalArgs(approval.tool_name, approval.args_json));

  const isOnceOnly = $derived(
    approval.risk_level === "host_exec" ||
      approval.risk_level === "host_acl_grant" ||
      approval.risk_level === "host_write" ||
      approval.risk_level === "lighthouse_spawn" ||
      approval.tool_name === "host_exec" ||
      approval.tool_name === "host_request_path_access" ||
      Boolean(approval.web_only) ||
      Boolean(approval.untrusted_turn),
  );

  const untrustedSummary = $derived(formatUntrustedEventsSummary(approval.untrusted_events));
  const untrustedTrustActions = $derived(buildUntrustedEventTrustActions(approval));
  const untrustedElicitationScope = $derived(untrustedTrustActions[0]?.trustEventScope);

  const untrustedApproveMenuItems = $derived<ActionSplitItem[]>(
    untrustedTrustActions.map((act, idx) => ({
      id: `${idx}:${act.scope}:${act.trustEventScope ?? ""}`,
      label: act.label,
      title: act.title,
      onSelect: () =>
        decide(act.decision, act.scope, Boolean(act.trustEvent), act.trustEventScope),
    }))
  );

  const scopeApproveMenuItems = $derived.by(() => {
    const items: ActionSplitItem[] = [
      {
        id: "ttl_30m",
        label: approval.domain ? `Allow ${approval.domain} (30m)` : "Allow for 30 minutes",
        onSelect: () => decide("approve", "ttl_30m"),
      },
    ];

    if (approval.topic_id) {
      items.push({
        id: "topic",
        label: approval.domain ? `Allow ${approval.domain} (topic)` : "Allow for topic",
        onSelect: () => decide("approve", "topic"),
      });
    }

    items.push({
      id: "session",
      label: approval.domain ? `Allow ${approval.domain} (session)` : "Allow for session",
      onSelect: () => decide("approve", "session"),
    });

    return items;
  });

  const escalationApproveMenuItems = $derived<ActionSplitItem[]>([
    {
      id: "once",
      label: "Once",
      onSelect: () => decide("approve", "once"),
    },
  ]);

  async function finishDecided(msg: string, toastKind: "ok" | "info") {
    appStore.toast(msg, toastKind);
    onDismiss?.(approval.id);

    if (typeof window !== "undefined") {
      window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
    }

    if (onDecided) {
      try {
        await onDecided();
      } catch {
        return;
      }
    }
  }

  async function decide(
    decision: 'approve' | 'deny',
    scope = '',
    trustEvent = false,
    trustEventScope?: 'actor' | 'category'
  ) {
    if (deciding) {
      return;
    }

    localDeciding = true;
    onDecideStart?.(approval.id);

    try {
      const body = buildApprovalDecidePayload(decision, scope, trustEvent, trustEventScope);

      await api('POST', `/v1/assistant/approvals/${encodeURIComponent(approval.id)}/decide`, body);
      const msg = approvalDecisionToast(approval, decision, scope, trustEvent, trustEventScope);
      await finishDecided(msg, decision === 'approve' ? 'ok' : 'info');
    } catch (err) {
      onDecideCancel?.(approval.id);
      const errObj = readJsonObject(err);
      const status = err instanceof ApiError ? err.status : readNumber(errObj?.status, 0);

      if (status === 409) {
        await finishDecided('Approval already decided', 'info');

        return;
      }

      localDeciding = false;
      const msg = readErrorMessage(err, 'Failed to decide approval');
      appStore.toast(msg, 'error');
    }
  }
</script>

{#if isElicitation}
  <div
    class="mt-0 px-[15px] py-[13px] rounded-[14px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_18%,var(--surface))] shadow-card min-w-0 max-w-full w-full wrap-anywhere break-words flex flex-col gap-2 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
  >
    <div class="flex items-start gap-2 min-w-0 [&>.badge]:flex-none [&>.badge]:mt-0.5">
      <Badge
        text={String(elicArgs.server_name || approval.mcp_server || 'mcp')}
        variant="info"
      />
      <Badge text={String(elicArgs.remote_tool || "confirm")} variant="warn" />
      {#if approval.untrusted_turn}
        <Badge text="untrusted event" variant="warn" />
      {/if}
      <strong class="flex-1 min-w-0 wrap-anywhere break-words leading-[1.35]">
        {elicArgs.title || approval.summary || "Confirm MCP action"}
      </strong>
    </div>
    {#if approval.untrusted_turn && untrustedSummary}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
        Triggered by untrusted event: {untrustedSummary}
      </div>
    {/if}
    {#if approval.hitl_reason}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
        Why flagged: {approval.hitl_reason}{approval.hitl_rule ? ` (${approval.hitl_rule})` : ""}
      </div>
    {/if}
    {#if approval.hitl_scorecard}
      <HITLScorecardBadge scorecard={approval.hitl_scorecard} />
    {/if}
    {#if elicArgs.message}
      <div class="text-xs min-w-0 wrap-anywhere break-words leading-[1.4]">
        <ChatMarkdown content={String(elicArgs.message)} />
      </div>
    {/if}
    {#if !isPending}
      <div class="self-start">
        <Badge
          text={statusStr}
          variant={statusStr === "executed" || statusStr === "approved" ? "ok" : "danger"}
        />
      </div>
    {:else}
      {#if untrustedTrustActions.length > 0}
        <label class="inline-flex items-center gap-1.5 text-xs text-text-muted cursor-pointer">
          <input type="checkbox" bind:checked={trustElicitationEvent} disabled={deciding} />
          <span>Trust triggering event ({untrustedSummary})</span>
        </label>
      {/if}
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
      >
        {#each elicitationOptions as opt}
          <button
            type="button"
            class={opt.className}
            disabled={deciding}
            onclick={() =>
              void decide(
                opt.isDeny ? "deny" : "approve",
                opt.value,
                !opt.isDeny && trustElicitationEvent,
                untrustedElicitationScope,
              )}
          >
            {opt.label}
          </button>
        {/each}
      </div>
    {/if}
  </div>
{:else if isEscalation}
  <div
    class="mt-0 px-[15px] py-[13px] rounded-[14px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] border-l-[3.5px] border-l-accent bg-[color-mix(in_srgb,var(--accent-soft)_18%,var(--surface))] shadow-card min-w-0 max-w-full w-full wrap-anywhere break-words flex flex-col gap-2 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
  >
    <div class="flex items-start gap-2 min-w-0 [&>.badge]:flex-none [&>.badge]:mt-0.5">
      <Badge text="frontier" variant="warn" />
      <strong class="flex-1 min-w-0 wrap-anywhere break-words leading-[1.35]">
        {approval.summary || `Use ${shortFrontier} for this request?`}
      </strong>
    </div>
    <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
      {escalationMeta}
    </div>
    {#if !isPending}
      <div class="self-start">
        <Badge
          text={statusStr}
          variant={statusStr === "executed" || statusStr === "approved" ? "ok" : "danger"}
        />
      </div>
    {:else}
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
      >
        <ActionSplitButton
          label={`Use ${shortFrontier} (this topic)`}
          variant="primary"
          disabled={deciding}
          items={escalationApproveMenuItems}
          onPrimary={() => decide("approve", "topic")}
        />
        <button
          type="button"
          class="btn btn-sm"
          disabled={deciding}
          onclick={() => void decide("deny")}
        >
          Use {shortFallback}
        </button>
      </div>
    {/if}
  </div>
{:else}
  <div
    class="mt-0 px-[15px] py-[13px] rounded-[14px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] border-l-[3.5px] border-l-warn-text bg-[color-mix(in_srgb,var(--warn-bg)_18%,var(--surface))] shadow-card min-w-0 max-w-full w-full wrap-anywhere break-words flex flex-col gap-2 [&_.btn]:max-md:min-h-[40px] [&_.btn]:max-md:px-[13px] [&_.btn]:max-md:py-2 [&_.btn]:max-md:text-[13.5px]"
  >
    <div class="flex items-start gap-2 min-w-0 [&>.badge]:flex-none [&>.badge]:mt-0.5">
      <Badge text={approval.risk_level || "approval"} variant="warn" />
      {#if approval.untrusted_turn}
        <Badge text="untrusted event" variant="warn" />
      {/if}
      <strong class="flex-1 min-w-0 wrap-anywhere break-words leading-[1.35]">
        {approval.summary || approval.tool_name || "Approval"}
      </strong>
    </div>
    {#if hostMetaLine}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
        {hostMetaLine}
      </div>
    {/if}
    {#if approval.untrusted_turn && untrustedSummary}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
        Triggered by untrusted event: {untrustedSummary}
      </div>
    {/if}
    {#if approval.hitl_reason}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words leading-[1.4]">
        Why flagged: {approval.hitl_reason}{approval.hitl_rule ? ` (${approval.hitl_rule})` : ""}
      </div>
    {/if}
    {#if approval.hitl_scorecard}
      <HITLScorecardBadge scorecard={approval.hitl_scorecard} />
    {/if}
    <pre
      class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-auto min-w-0 max-w-full w-full max-h-[220px] m-0 [&_code]:wrap-anywhere [&_code]:break-words"
    ><code>{formattedArgs}</code></pre>
    {#if !isPending}
      <div class="self-start">
        <Badge
          text={statusStr}
          variant={statusStr === "executed" || statusStr === "approved" ? "ok" : "danger"}
        />
      </div>
    {:else if approval.risk_level === "hitl_policy"}
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
      >
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={deciding}
          onclick={() => void decide("approve", "once")}
        >
          Confirm
        </button>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={deciding}
          onclick={() => void decide("deny")}
        >
          Deny
        </button>
      </div>
    {:else if isOnceOnly}
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
      >
        <ActionSplitButton
          label="Approve once"
          variant="primary"
          disabled={deciding}
          items={untrustedApproveMenuItems}
          onPrimary={() => decide("approve", "once")}
        />
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={deciding}
          onclick={() => void decide("deny")}
        >
          Deny
        </button>
      </div>
    {:else}
      <div
        class="flex flex-wrap items-center gap-1.5 [&_.btn]:whitespace-normal [&_.btn]:max-w-full [&_.btn]:text-center [&_.btn]:leading-[1.3] [&_.btn]:wrap-anywhere"
      >
        <ActionSplitButton
          label="Approve"
          variant="primary"
          disabled={deciding}
          items={scopeApproveMenuItems}
          onPrimary={() => decide("approve", "once")}
        />
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={deciding}
          onclick={() => void decide("deny")}
        >
          Deny
        </button>
      </div>
    {/if}
  </div>
{/if}
