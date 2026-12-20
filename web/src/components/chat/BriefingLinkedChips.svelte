<script lang="ts">
  import { api } from "../../lib/api";
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import {
    attachSessionToBriefing,
    detachSessionFromBriefing,
    formatShortSessionId,
  } from "../../lib/chat/sessionOwnerApi";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BriefingLinkedTopic } from "../../lib/triageTypes";
  import type { AgentSession } from "../../lib/types";

  interface Props {
    item: BriefingItem;
    busy?: boolean;
    showAttach?: boolean;
    onFocusTopic?: (topicID: string, channelID?: string) => Promise<void> | void;
    onChanged?: () => Promise<void> | void;
  }

  let { item, busy = false, showAttach = true, onFocusTopic, onChanged }: Props = $props();

  let attachOpen = $state(false);
  let sessions = $state<AgentSession[]>([]);
  let loadingSessions = $state(false);
  let selectedSessionId = $state("");
  let mutating = $state(false);

  const linkedTopics = $derived(item.linked_topics ?? []);
  const attachedSessions = $derived(item.attached_sessions ?? []);

  function topicPillCls(lt: BriefingLinkedTopic) {
    if (lt.status === "ongoing" && lt.needs_user) {
      return "border-warn bg-warn-soft/50 text-warn-text";
    }

    if (lt.status === "ongoing") {
      return "border-border bg-surface-alt/70 hover:bg-surface-alt text-accent-text";
    }

    return "border-border-subtle bg-surface-alt/35 text-text-soft hover:text-text";
  }

  function topicStatusTag(lt: BriefingLinkedTopic) {
    if (lt.status === "ongoing" && lt.needs_user) {
      return "needs input";
    }

    if (lt.status === "done") {
      return "done";
    }

    if (lt.status === "archived") {
      return "archived";
    }

    return "open";
  }

  async function toggleAttach() {
    attachOpen = !attachOpen;

    if (attachOpen && sessions.length === 0 && !loadingSessions) {
      loadingSessions = true;

      try {
        const res = await api<{ sessions?: AgentSession[] }>("GET", "/v1/sessions");
        sessions = Array.isArray(res.sessions) ? res.sessions : [];

        if (sessions.length > 0 && !selectedSessionId) {
          selectedSessionId = sessions[0].session_id;
        }
      } catch (err) {
        appStore.toast(readErrorMessage(err, "Failed to load sessions"), "warn");
      } finally {
        loadingSessions = false;
      }
    }
  }

  async function submitAttach() {
    const sid = selectedSessionId.trim();

    if (!sid || mutating) {
      return;
    }

    mutating = true;

    try {
      await attachSessionToBriefing(item.digest_id, sid);
      attachOpen = false;
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to attach session"), "error");
    } finally {
      mutating = false;
    }
  }

  async function handleDetach(sessionId: string) {
    if (mutating) {
      return;
    }

    mutating = true;

    try {
      await detachSessionFromBriefing(item.digest_id, sessionId);
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to detach session"), "error");
    } finally {
      mutating = false;
    }
  }
</script>

{#if linkedTopics.length > 0 || attachedSessions.length > 0 || attachOpen}
  <div class="flex flex-wrap items-center gap-1 pl-4">
    {#each linkedTopics as lt (lt.topic_id)}
      <button
        type="button"
        class={`inline-flex items-center gap-1 px-1.5 py-[1px] rounded-[5px] border text-[10.5px] font-mono cursor-pointer ${topicPillCls(lt)}`}
        title={`${lt.title || lt.slug} (${lt.status})`}
        onclick={() => void onFocusTopic?.(lt.topic_id, lt.channel_id || item.channel_id)}
      >
        <span>${lt.slug || lt.topic_id}</span>
        <span class="opacity-75">· {topicStatusTag(lt)}</span>
      </button>
    {/each}

    {#each attachedSessions as sess (sess.session_id)}
      <span
        class="inline-flex items-center gap-1 px-1.5 py-[1px] rounded-[5px] border border-border-subtle bg-surface-2/60 text-[10.5px] font-mono text-text-muted"
        title={sess.topic_slug ? `Owned by topic $${sess.topic_slug}` : "Attached directly to briefing"}
      >
        <span>{formatShortSessionId(sess.session_id)}</span>
        {#if sess.topic_slug}
          <span class="text-text-soft">(via ${sess.topic_slug})</span>
        {/if}
        {#if sess.source === "direct"}
          <button
            type="button"
            class="border-0 bg-transparent p-0 text-[10.5px] text-text-soft hover:text-danger-text cursor-pointer"
            title="Detach session from briefing"
            aria-label={`Detach ${sess.session_id}`}
            disabled={busy || mutating}
            onclick={() => void handleDetach(sess.session_id)}
          >
            ×
          </button>
        {/if}
      </span>
    {/each}

    {#if showAttach && !attachOpen}
      <button
        type="button"
        class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-dashed border-border-subtle bg-transparent hover:bg-surface-alt text-[10px] text-text-soft cursor-pointer"
        disabled={busy || mutating}
        onclick={() => void toggleAttach()}
      >
        + Session
      </button>
    {/if}
  </div>
{:else if showAttach}
  <div class="flex items-center pl-4">
    <button
      type="button"
      class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-dashed border-border-subtle bg-transparent hover:bg-surface-alt text-[10px] text-text-soft cursor-pointer"
      disabled={busy || mutating}
      onclick={() => void toggleAttach()}
    >
      + Session
    </button>
  </div>
{/if}

{#if attachOpen}
  <div class="flex flex-wrap items-center gap-1.5 pl-4 text-[11px]">
    {#if loadingSessions}
      <span class="text-text-soft">Loading sessions…</span>
    {:else if sessions.length === 0}
      <span class="text-text-soft">No live sessions</span>
    {:else}
      <select
        class="min-w-0 max-w-[180px] rounded border border-border-strong bg-bg px-1.5 py-0.5 text-[11px] text-text"
        bind:value={selectedSessionId}
      >
        {#each sessions as s (s.session_id)}
          <option value={s.session_id}>{s.name || formatShortSessionId(s.session_id)} ({s.device})</option>
        {/each}
      </select>
      <button type="button" class="btn px-2 py-[1px] text-[11px]" disabled={mutating} onclick={() => void submitAttach()}>
        Attach
      </button>
    {/if}
    <button type="button" class="btn px-1.5 py-[1px] text-[11px]" onclick={() => { attachOpen = false; }}>
      Cancel
    </button>
  </div>
{/if}
