<script lang="ts">
  import { ApiError, api, relTime } from "../../lib/api";
  import {
    type ApprovalCardAction,
    buildApprovalCardActions,
    buildApprovalDecidePayload,
  } from "../../lib/approvalActions";
  import { formatUntrustedEventsSummary, parseHostExecApprovalDetails } from "../../lib/chat/messages";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { ApprovalRecord } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";

  interface Props {
    approvals: ApprovalRecord[];
    isModal: boolean;
    onNavigate: (hash: string) => void;
    onDismissLocally: (approvalID: string) => void;
    onRefreshQuietly: () => Promise<void>;
  }

  let { approvals, isModal, onNavigate, onDismissLocally, onRefreshQuietly }: Props = $props();

  let busyIds = $state<Record<string, boolean>>({});

  function setBusy(id: string, on: boolean) {
    const next = { ...busyIds };

    if (on) {
      next[id] = true;
    } else {
      delete next[id];
    }

    busyIds = next;
  }

  function formatHostDetailLine(apr: ApprovalRecord) {
    if (apr.tool_name !== "host_exec") {
      return "";
    }

    const hostInfo = parseHostExecApprovalDetails(apr.args_json);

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
  }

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

  async function decideApproval(apr: ApprovalRecord, act: ApprovalCardAction) {
    if (busyIds[apr.id]) {
      return;
    }

    setBusy(apr.id, true);

    try {
      const body = buildApprovalDecidePayload(
        act.decision,
        act.scope,
        Boolean(act.trustEvent),
        act.trustEventScope
      );

      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(apr.id)}/decide`, body);

      appStore.toast(
        formatInboxDecisionToast(act),
        act.decision === "approve" ? "ok" : "info"
      );

      onDismissLocally(apr.id);
      await onRefreshQuietly();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;

      if (apiErr && apiErr.status === 409) {
        appStore.toast("Approval already decided", "info");
        onDismissLocally(apr.id);
        await onRefreshQuietly();

        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to decide approval", "error");
    } finally {
      setBusy(apr.id, false);
    }
  }
</script>

{#if approvals.length > 0}
  <Section title={`Approvals (${approvals.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each approvals as apr (apr.id)}
        {@const hostDetail = formatHostDetailLine(apr)}
        {@const untrustedSummary = formatUntrustedEventsSummary(apr.untrusted_events)}
        {@const aprBusy = Boolean(busyIds[apr.id])}
        {@const chatHref = `#chat/${encodeURIComponent(apr.channel_id || "general")}${apr.topic_id ? `?topic=${encodeURIComponent(apr.topic_id)}` : ""}`}
        <article
          class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0 border-l-[3.5px] border-l-warn"
        >
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge text="Approval" variant="danger" />
              {#if apr.untrusted_turn}
                <Badge text="Untrusted event" variant="warn" />
              {/if}
              <strong>{apr.tool_name || "Tool Approval"}</strong>
            </div>
            <span class="text-xs text-text-soft">
              #{apr.channel_id || "general"} · {relTime(apr.created_at)}
            </span>
          </div>
          {#if apr.summary}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {apr.summary}
            </div>
          {/if}
          {#if hostDetail}
            <div class="text-xs text-text-soft">{hostDetail}</div>
          {/if}
          {#if apr.untrusted_turn && untrustedSummary}
            <div class="text-xs text-text-soft">
              Triggered by untrusted event: {untrustedSummary}
            </div>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            {#each buildApprovalCardActions(apr) as act (`${act.decision}:${act.scope}:${act.trustEventScope ?? ""}:${act.label}`)}
              <button
                type="button"
                class={act.className}
                title={act.title}
                disabled={aprBusy}
                onclick={() => void decideApproval(apr, act)}
              >
                {act.label}
              </button>
            {/each}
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
        </article>
      {/each}
    </div>
  </Section>
{/if}
