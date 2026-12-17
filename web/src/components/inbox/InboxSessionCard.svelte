<script lang="ts">
  import { parseQuestionOptions } from "../../lib/agents";
  import { ApiError, api, formatDuration, relTime } from "../../lib/api";
  import { getStringProp, isNumber } from "../../lib/decode";
  import {
    canRemoteApproveAgent,
    formatAttentionStateBadge,
    formatSessionLatestText,
  } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession } from "../../lib/types";
  import SessionDiffStat from "../agents/SessionDiffStat.svelte";
  import Badge from "../Badge.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";

  interface Props {
    session: AgentSession;
    expanded: boolean;
    onToggleExpanded: () => void;
    onNavigate: (hash: string) => void;
    onInspectAgent: (sid: string) => void;
    onFollowUpAgent: (ag: AgentSession) => void;
    onRefresh: () => Promise<void>;
  }

  let {
    session,
    expanded,
    onToggleExpanded,
    onNavigate,
    onInspectAgent,
    onFollowUpAgent,
    onRefresh,
  }: Props = $props();

  let busy = $state(false);

  const isWaiting = $derived(
    session.state === "waiting_permission" || session.state === "waiting_question"
  );

  const stBadge = $derived(formatAttentionStateBadge(session.state));
  const latestText = $derived(formatSessionLatestText(session));
  const repoLabel = $derived(session.repo ? `${session.repo}${session.branch ? `@${session.branch}` : ""}` : "");

  const metaParts = $derived.by(() => {
    const ageSecs =
      isWaiting && isNumber(session.waiting_seconds)
        ? session.waiting_seconds
        : session.state_age_seconds;

    const ageLabel =
      isNumber(ageSecs) && ageSecs > 0 ? formatDuration(ageSecs) : relTime(session.updated_at);

    return [
      `${session.harness || "agent"} · ${session.device || "unknown"}`,
      repoLabel,
      ageLabel,
    ].filter(Boolean);
  });

  const remoteApproveOK = $derived(isWaiting && canRemoteApproveAgent(session));

  const questionOptions = $derived(
    isWaiting && session.state === "waiting_question"
      ? parseQuestionOptions(session.pending_action?.options)
      : []
  );

  const uiHint = $derived.by(() => {
    const rawUi = session.effective_capabilities?.remote_ui || session.capabilities?.remote_ui;

    return (rawUi || "provider app").replaceAll("_", " ");
  });

  const inspectMenuItems = $derived<ActionSplitItem[]>([
    {
      id: "ask-assistant",
      label: "Ask Assistant",
      description: "Queue a background session investigation",
      onSelect: () => askAssistant(),
    },
  ]);

  const idleReplyMenuItems = $derived<ActionSplitItem[]>([
    {
      id: "inspect",
      label: "Inspect",
      onSelect: () => {
        onInspectAgent(session.session_id);
      },
    },
    {
      id: "ask-assistant",
      label: "Ask Assistant",
      onSelect: () => askAssistant(),
    },
  ]);

  const questionMenuConfig = $derived.by(() => {
    if (questionOptions.length === 0) {
      return null;
    }

    if (questionOptions.length <= 2) {
      const items: ActionSplitItem[] = [];

      if (questionOptions[1]) {
        const secondOpt = questionOptions[1];

        items.push({
          id: `opt:1:${secondOpt}`,
          label: secondOpt,
          onSelect: () =>
            respondSession({
              decision: "answer",
              option_index: 2,
              answer: secondOpt,
            }),
        });
      }

      items.push({
        id: "other",
        label: "Other…",
        onSelect: () => {
          onInspectAgent(session.session_id);
        },
      });

      return {
        label: questionOptions[0],
        items,
        onPrimary: () =>
          respondSession({
            decision: "answer",
            option_index: 1,
            answer: questionOptions[0],
          }),
      };
    }

    const items: ActionSplitItem[] = questionOptions.map((opt, idx) => ({
      id: `opt:${idx}:${opt}`,
      label: opt,
      onSelect: () =>
        respondSession({
          decision: "answer",
          option_index: idx + 1,
          answer: opt,
        }),
    }));

    items.push({
      id: "other",
      label: "Other…",
      onSelect: () => {
        onInspectAgent(session.session_id);
      },
    });

    return {
      label: "Answer…",
      items,
      onPrimary: () => {
        onInspectAgent(session.session_id);
      },
    };
  });

  async function ackSession() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await api("POST", `/v1/assistant/attention/sessions/${encodeURIComponent(session.session_id)}/ack`, {
        state_changed_at: session.state_changed_at || session.updated_at || "",
      });
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to acknowledge session", "error");
    } finally {
      busy = false;
    }
  }

  async function askAssistant() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/attention/sessions/${encodeURIComponent(session.session_id)}/investigate`
      );

      const targetCh = res?.channel_id || "general";
      appStore.toast(`Queued inspection in #${targetCh}`, "ok");

      if (res?.topic_id) {
        onNavigate(
          `#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(res.topic_id)}`
        );
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to start investigation", "error");
    } finally {
      busy = false;
    }
  }

  async function respondSession(payload: {
    decision: "approve" | "deny" | "answer";
    option_index?: number;
    answer?: string;
  }) {
    if (busy) {
      return;
    }

    busy = true;

    try {
      const res = await api<{ decision: string; via: string }>(
        "POST",
        `/v1/sessions/${encodeURIComponent(session.session_id)}/respond`,
        {
          action_id: session.pending_action?.action_id || "",
          ...payload,
        }
      );

      appStore.toast(`Sent ${res.decision} via ${res.via}`, "ok");
      await onRefresh();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;
      const code = getStringProp(apiErr?.data, "error");

      if (code === "action_already_resolved" || apiErr?.status === 409) {
        appStore.toast("Already resolved locally", "info");
        await onRefresh();

        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to respond to session", "error");
    } finally {
      busy = false;
    }
  }
</script>

<article
  class={`flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card shrink-0 min-w-0 overflow-hidden border-l-[3.5px] ${
    isWaiting ? "border-l-warn" : "border-l-secondary"
  }`}
>
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      <Badge text={stBadge.label} variant={stBadge.variant} />
      <button
        type="button"
        class="flex items-center gap-1.5 min-w-0 max-w-full text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
        aria-expanded={expanded}
        onclick={onToggleExpanded}
      >
        <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
        <span class={expanded ? "min-w-0 wrap-anywhere break-words" : "min-w-0 truncate"}>
          {session.name || session.title || session.session_id}
        </span>
      </button>
      <SessionDiffStat stat={session.git_diff_stat} />
    </div>
    <span class="text-xs text-text-soft min-w-0 max-w-full wrap-anywhere break-words">
      {metaParts.join(" · ")}
    </span>
  </div>

  {#if session.external_links && session.external_links.length > 0}
    <ExternalLinkChips links={session.external_links} compact={true} max={3} />
  {/if}

  {#if expanded}
    {#if latestText}
      <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-4">
        {latestText}
      </div>
    {/if}

    <div class="flex flex-wrap items-center gap-2 mt-0.5">
      {#if remoteApproveOK && session.state === "waiting_permission"}
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={busy}
          onclick={() => void respondSession({ decision: "approve" })}
        >
          Approve
        </button>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={busy}
          onclick={() => void respondSession({ decision: "deny" })}
        >
          Deny
        </button>
        <ActionSplitButton
          label="Inspect"
          disabled={busy}
          items={inspectMenuItems}
          onPrimary={() => onInspectAgent(session.session_id)}
        />
      {:else if remoteApproveOK && session.state === "waiting_question"}
        {#if questionMenuConfig}
          <ActionSplitButton
            label={questionMenuConfig.label}
            variant="primary"
            disabled={busy}
            items={questionMenuConfig.items}
            onPrimary={questionMenuConfig.onPrimary}
          />
        {:else}
          <button
            type="button"
            class="btn btn-sm btn-primary"
            disabled={busy}
            onclick={() => onInspectAgent(session.session_id)}
          >
            Answer
          </button>
        {/if}
        <ActionSplitButton
          label="Inspect"
          disabled={busy}
          items={inspectMenuItems}
          onPrimary={() => onInspectAgent(session.session_id)}
        />
      {:else if isWaiting && !remoteApproveOK}
        <Badge text={`Approve in ${uiHint}`} variant="neutral" />
        <ActionSplitButton
          label="Inspect"
          variant="primary"
          disabled={busy}
          items={inspectMenuItems}
          onPrimary={() => onInspectAgent(session.session_id)}
        />
      {:else}
        <ActionSplitButton
          label="Reply"
          variant="primary"
          disabled={busy}
          items={idleReplyMenuItems}
          onPrimary={() => onFollowUpAgent(session)}
        />
      {/if}

      <button
        type="button"
        class="btn btn-sm"
        disabled={busy}
        onclick={() => void ackSession()}
      >
        Done
      </button>
    </div>
  {:else if latestText}
    <div class="text-xs text-text-soft min-w-0 truncate">{latestText}</div>
  {/if}
</article>
