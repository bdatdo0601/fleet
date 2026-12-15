<script lang="ts">
  import { ApiError, api, relTime } from "../../lib/api";
  import {
    type ApprovalCardAction,
    buildApprovalCardActions,
    buildApprovalDecidePayload,
  } from "../../lib/approvalActions";
  import {
    formatUntrustedEventsSummary,
    parseHostExecApprovalDetails,
  } from "../../lib/chat/messages";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { ApprovalRecord } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import ApprovalProvenanceBox from "./ApprovalProvenanceBox.svelte";

  interface Props {
    approval: ApprovalRecord;
    isModal: boolean;
    expanded: boolean;
    onToggleExpanded: () => void;
    onNavigate: (hash: string) => void;
    onDismissLocally: (approvalID: string) => void;
    onRefreshQuietly: () => Promise<void>;
  }

  let {
    approval,
    isModal,
    expanded,
    onToggleExpanded,
    onNavigate,
    onDismissLocally,
    onRefreshQuietly,
  }: Props = $props();

  let busy = $state(false);

  const hostDetail = $derived.by(() => {
    if (approval.tool_name !== "host_exec") {
      return "";
    }

    const hostInfo = parseHostExecApprovalDetails(approval.args_json);

    if (!hostInfo) {
      return "";
    }

    return [
      hostInfo.tier,
      hostInfo.writable ? "writable" : "read-only",
      hostInfo.loc,
      hostInfo.purpose ? `Purpose: ${hostInfo.purpose}` : "",
      hostInfo.jevLabel ? `jev: ${hostInfo.jevLabel}` : "",
      hostInfo.cmd ? `$ ${hostInfo.cmd}` : "",
    ]
      .filter(Boolean)
      .join(" · ");
  });

  const untrustedSummary = $derived(formatUntrustedEventsSummary(approval.untrusted_events));

  const chatHref = $derived(
    `#chat/${encodeURIComponent(approval.channel_id || "general")}${
      approval.topic_id ? `?topic=${encodeURIComponent(approval.topic_id)}` : ""
    }`
  );

  const allActions = $derived(buildApprovalCardActions(approval));

  const approveActions = $derived(allActions.filter((act) => act.decision === "approve"));

  const denyActions = $derived(allActions.filter((act) => act.decision !== "approve"));

  const primaryApprove = $derived(approveActions[0] ?? null);

  const secondaryApproveItems = $derived<ActionSplitItem[]>(
    approveActions.slice(1).map((act, idx) => ({
      id: `${idx}:${act.scope}:${act.trustEventScope ?? ""}:${act.label}`,
      label: act.label,
      title: act.title,
      onSelect: () => decideApproval(act),
    }))
  );

  const primaryDeny = $derived(denyActions[0] ?? null);

  const secondaryDenyItems = $derived<ActionSplitItem[]>(
    denyActions.slice(1).map((act, idx) => ({
      id: `${idx}:${act.scope}:${act.label}`,
      label: act.label,
      title: act.title,
      variant: "danger",
      onSelect: () => decideApproval(act),
    }))
  );

  function formatInboxDecisionToast(act: ApprovalCardAction) {
    if (act.decision !== "approve") {
      return "Denied";
    }

    if (!act.trustEvent) {
      return "Approved";
    }

    return act.trustEventScope === "category"
      ? "Approved and trusted event type"
      : "Approved and trusted event";
  }

  async function decideApproval(act: ApprovalCardAction) {
    if (busy) {
      return;
    }

    busy = true;

    try {
      const body = buildApprovalDecidePayload(
        act.decision,
        act.scope,
        Boolean(act.trustEvent),
        act.trustEventScope
      );

      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(approval.id)}/decide`, body);

      appStore.toast(
        formatInboxDecisionToast(act),
        act.decision === "approve" ? "ok" : "info"
      );

      onDismissLocally(approval.id);
      await onRefreshQuietly();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;

      if (apiErr && apiErr.status === 409) {
        appStore.toast("Approval already decided", "info");
        onDismissLocally(approval.id);
        await onRefreshQuietly();

        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to decide approval", "error");
    } finally {
      busy = false;
    }
  }
</script>

<article
  class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0 overflow-hidden border-l-[3.5px] border-l-warn"
>
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      <Badge text="Approval" variant="danger" />
      {#if approval.untrusted_turn}
        <Badge text="Untrusted event" variant="warn" />
      {/if}
      <button
        type="button"
        class="flex items-center gap-1.5 min-w-0 max-w-full text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
        aria-expanded={expanded}
        onclick={onToggleExpanded}
      >
        <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
        <span class={expanded ? "min-w-0 wrap-anywhere break-words" : "min-w-0 truncate"}>
          {approval.tool_name || "Tool Approval"}
        </span>
      </button>
    </div>
    <span class="text-xs text-text-soft min-w-0 max-w-full wrap-anywhere break-words">
      #{approval.channel_id || "general"} · {relTime(approval.created_at)}
    </span>
  </div>

  {#if expanded}
    {#if approval.summary}
      <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-4">
        {approval.summary}
      </div>
    {/if}

    {#if hostDetail}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words">{hostDetail}</div>
    {/if}

    {#if approval.untrusted_turn && untrustedSummary}
      <div class="text-xs text-text-soft min-w-0 wrap-anywhere break-words">Triggered by untrusted event: {untrustedSummary}</div>
    {/if}

    <ApprovalProvenanceBox {approval} {onNavigate} />

    <div class="flex flex-wrap items-center gap-2 mt-0.5">
      {#if primaryApprove}
        <ActionSplitButton
          label={primaryApprove.label}
          title={primaryApprove.title}
          variant="primary"
          disabled={busy}
          items={secondaryApproveItems}
          onPrimary={() => decideApproval(primaryApprove)}
        />
      {/if}

      {#if primaryDeny}
        <ActionSplitButton
          label={primaryDeny.label}
          title={primaryDeny.title}
          variant="danger"
          disabled={busy}
          items={secondaryDenyItems}
          onPrimary={() => decideApproval(primaryDeny)}
        />
      {/if}

      <a
        href={chatHref}
        class="btn btn-sm"
        onclick={(e) => {
          if (isModal) {
            e.preventDefault();
            onNavigate(chatHref);
          }
        }}
      >
        Open Chat
      </a>
    </div>
  {:else if approval.summary}
    <div class="text-xs text-text-soft min-w-0 truncate">{approval.summary}</div>
  {/if}
</article>
