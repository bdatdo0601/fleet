<script lang="ts">
  import { parseQuestionOptions } from "../../lib/agents";
  import { ApiError, api, formatDuration, relTime } from "../../lib/api";
  import { resolveTopicTone } from "../../lib/chat/topics";
  import { getStringProp } from "../../lib/decode";
  import {
    canRemoteApproveAgent,
    formatAttentionStateBadge,
    formatSessionLatestText,
    sourceBadgeVariant,
  } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession, ChatTopic } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";

  interface Props {
    sessions: AgentSession[];
    topics: ChatTopic[];
    onNavigate: (hash: string) => void;
    onInspectAgent: (sid: string) => void;
    onFollowUpAgent: (ag: AgentSession) => void;
    onRefresh: () => Promise<void>;
  }

  let { sessions, topics, onNavigate, onInspectAgent, onFollowUpAgent, onRefresh }: Props = $props();

  let busyMap = $state<Record<string, boolean>>({});

  function setBusy(key: string, on: boolean) {
    const next = { ...busyMap };

    if (on) {
      next[key] = true;
    } else {
      delete next[key];
    }

    busyMap = next;
  }

  async function ackSession(ag: AgentSession) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/ack`, {
        state_changed_at: ag.state_changed_at || ag.updated_at || "",
      });
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to acknowledge session", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function askAssistant(ag: AgentSession) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/investigate`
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
      setBusy(key, false);
    }
  }

  async function respondSession(
    ag: AgentSession,
    payload: { decision: "approve" | "deny" | "answer"; option_index?: number; answer?: string }
  ) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const res = await api<{ decision: string; via: string }>(
        "POST",
        `/v1/sessions/${encodeURIComponent(ag.session_id)}/respond`,
        {
          action_id: ag.pending_action?.action_id || "",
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
      setBusy(key, false);
    }
  }

  async function actTopic(top: ChatTopic, action: string, hours = 0) {
    const topicId = top.topic_id || top.id || "";
    const key = `top:${topicId}`;

    if (!topicId || busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/attention/topics/${encodeURIComponent(topicId)}/action`, {
        action,
        hours,
      });
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Topic action failed", "error");
    } finally {
      setBusy(key, false);
    }
  }
</script>

{#if sessions.length > 0}
  <Section title={`Live Sessions (${sessions.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each sessions as ag (ag.session_id)}
        {@const isWaiting = ag.state === "waiting_permission" || ag.state === "waiting_question"}
        {@const stBadge = formatAttentionStateBadge(ag.state)}
        {@const latestText = formatSessionLatestText(ag)}
        {@const repoLabel = ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : ""}
        {@const ageSecs =
          isWaiting && typeof ag.waiting_seconds === "number"
            ? ag.waiting_seconds
            : ag.state_age_seconds}
        {@const metaParts = [
          `${ag.harness || "agent"} · ${ag.device || "unknown"}`,
          repoLabel,
          ag.git_diff_stat || "",
          typeof ageSecs === "number" && ageSecs > 0 ? formatDuration(ageSecs) : relTime(ag.updated_at),
        ].filter(Boolean)}
        {@const remoteApproveOK = isWaiting && canRemoteApproveAgent(ag)}
        {@const questionOptions =
          isWaiting && ag.state === "waiting_question"
            ? parseQuestionOptions(ag.pending_action?.options)
            : []}
        {@const capsObj = (ag.effective_capabilities || ag.capabilities || {}) as { remote_ui?: string }}
        {@const uiHint = (capsObj.remote_ui || "provider app").replace(/_/g, " ")}
        {@const agBusy = Boolean(busyMap[`ag:${ag.session_id}`])}

        <article
          class={`flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card shrink-0 min-w-0 overflow-hidden border-l-[3.5px] ${
            isWaiting ? "border-l-warn" : "border-l-secondary"
          }`}
        >
          <div class="flex flex-wrap items-baseline justify-between gap-2 min-w-0">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0 max-w-full">
              <Badge text={stBadge.label} variant={stBadge.variant} />
              <strong class="min-w-0 wrap-anywhere break-words">{ag.name || ag.title || ag.session_id}</strong>
            </div>
            <span class="text-xs text-text-soft min-w-0 wrap-anywhere break-words">{metaParts.join(" · ")}</span>
          </div>
          {#if latestText}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-4">
              {latestText}
            </div>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            {#if remoteApproveOK && ag.state === "waiting_permission"}
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={agBusy}
                onclick={() => void respondSession(ag, { decision: "approve" })}
              >
                Approve
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={agBusy}
                onclick={() => void respondSession(ag, { decision: "deny" })}
              >
                Deny
              </button>
            {:else if remoteApproveOK && ag.state === "waiting_question" && questionOptions.length > 0}
              {#each questionOptions as opt, idx (`${idx}:${opt}`)}
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={agBusy}
                  onclick={() =>
                    void respondSession(ag, {
                      decision: "answer",
                      option_index: idx + 1,
                      answer: opt,
                    })}
                >
                  {opt}
                </button>
              {/each}
              <button
                type="button"
                class="btn btn-sm"
                disabled={agBusy}
                onclick={() => onInspectAgent(ag.session_id)}
              >
                Other…
              </button>
            {:else if remoteApproveOK && ag.state === "waiting_question"}
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={agBusy}
                onclick={() => onInspectAgent(ag.session_id)}
              >
                Answer
              </button>
            {:else if isWaiting && !remoteApproveOK}
              <Badge text={`Approve in ${uiHint}`} variant="neutral" />
            {/if}

            {#if !isWaiting}
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={agBusy}
                onclick={() => onFollowUpAgent(ag)}
              >
                Reply
              </button>
            {/if}

            <button
              type="button"
              class={isWaiting && !remoteApproveOK ? "btn btn-sm btn-primary" : "btn btn-sm"}
              disabled={agBusy}
              onclick={() => onInspectAgent(ag.session_id)}
            >
              Inspect
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={agBusy}
              onclick={() => void askAssistant(ag)}
            >
              Ask Assistant
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={agBusy}
              onclick={() => void ackSession(ag)}
            >
              Done
            </button>
          </div>
        </article>
      {/each}
    </div>
  </Section>
{/if}

{#if topics.length > 0}
  <Section title={`Action Items (${topics.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each topics as top (top.topic_id || top.id || top.slug || top.title)}
        {@const topicId = top.topic_id || top.id || ""}
        {@const tone = resolveTopicTone(topicId)}
        {@const topBusy = Boolean(busyMap[`top:${topicId}`])}
        {@const chatHash = `#chat/${encodeURIComponent(top.channel_id || "general")}?topic=${encodeURIComponent(topicId)}`}
        <article
          class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card shrink-0 min-w-0 overflow-hidden data-[topic-tone]:border-l-[3.5px] data-[topic-tone]:border-l-topic-accent"
          data-topic-tone={tone >= 0 ? String(tone) : undefined}
        >
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge text={top.source || "ops"} variant={sourceBadgeVariant(top.source)} />
              <strong>{top.title || top.slug || topicId}</strong>
            </div>
            <span class="text-xs text-text-soft">#{top.channel_id} · {relTime(top.updated_at)}</span>
          </div>
          {#if top.summary}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {top.summary}
            </div>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            <button type="button" class="btn btn-sm btn-primary" onclick={() => onNavigate(chatHash)}>
              Open
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={topBusy}
              onclick={() => void actTopic(top, "done")}
            >
              Done
            </button>
            {#if top.can_mute}
              <button
                type="button"
                class="btn btn-sm"
                disabled={topBusy}
                onclick={() => void actTopic(top, "snooze", 4)}
              >
                Snooze 4h
              </button>
              <button
                type="button"
                class="btn btn-sm"
                disabled={topBusy}
                onclick={() => void actTopic(top, "mute")}
              >
                {top.mute_label || "Mute"}
              </button>
            {/if}
          </div>
        </article>
      {/each}
    </div>
  </Section>
{/if}
