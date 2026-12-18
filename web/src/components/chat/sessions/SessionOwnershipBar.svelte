<script lang="ts">
  import { api } from "../../../lib/api";
  import {
    attachSessionToBriefing,
    attachSessionToTopic,
    createTopicForSession,
    detachSessionFromBriefing,
    detachSessionFromTopic,
    formatOwnerChipLabel,
  } from "../../../lib/chat/sessionOwnerApi";
  import type { TopicRecord } from "../../../lib/chat/topics";
  import { readErrorMessage } from "../../../lib/decode";
  import { appStore } from "../../../lib/stores/app.svelte";
  import type { LiveBriefingBoard, LiveBriefingItem, SessionOwnerSummary } from "../../../lib/triageTypes";

  interface Props {
    sessionId: string;
    sessionName?: string;
    owner?: SessionOwnerSummary;
    isClosed?: boolean;
    onOwnerChanged?: () => Promise<void> | void;
  }

  let { sessionId, sessionName = "", owner, isClosed = false, onOwnerChanged }: Props = $props();

  let pickerOpen = $state(false);
  let loadingTargets = $state(false);
  let busy = $state(false);
  let topics = $state<TopicRecord[]>([]);
  let briefings = $state<LiveBriefingItem[]>([]);
  let selectedTarget = $state("");

  const ownerLabel = $derived(formatOwnerChipLabel(owner));

  function focusOwnedTopic() {
    if (owner?.owner_kind === "topic" && owner.owner_id) {
      const ch = owner.channel_id || "general";
      appStore.navigate(`#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(owner.owner_id)}`);
    }
  }

  function pickDefaultTarget(nextTopics: TopicRecord[], nextBriefings: LiveBriefingItem[]) {
    if (selectedTarget) {
      return;
    }

    if (nextTopics.length > 0) {
      selectedTarget = `topic:${nextTopics[0].id}`;
    } else if (nextBriefings.length > 0) {
      selectedTarget = `briefing:${nextBriefings[0].digest_id}`;
    }
  }

  async function loadTargets() {
    loadingTargets = true;

    try {
      const [topRes, brRes] = await Promise.all([
        api<{ topics?: TopicRecord[] }>("GET", "/v1/assistant/topics?all=1&include_archived=0"),
        api<LiveBriefingBoard>("GET", "/v1/assistant/briefing"),
      ]);

      const rawTopics = Array.isArray(topRes.topics) ? topRes.topics : [];
      topics = rawTopics.filter((t) => t.status === "ongoing");
      briefings = Array.isArray(brRes.items) ? brRes.items : [];
      pickDefaultTarget(topics, briefings);
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to load targets"), "warn");
    } finally {
      loadingTargets = false;
    }
  }

  function togglePicker(ev: MouseEvent) {
    ev.stopPropagation();
    pickerOpen = !pickerOpen;

    if (pickerOpen && !loadingTargets) {
      void loadTargets();
    }
  }

  async function applySelection(ev: MouseEvent) {
    ev.stopPropagation();

    if (!selectedTarget || busy) {
      return;
    }

    const [kind, id] = selectedTarget.split(":");

    if (!(kind && id)) {
      return;
    }

    busy = true;

    try {
      if (kind === "topic") {
        await attachSessionToTopic(id, sessionId);
      } else {
        await attachSessionToBriefing(id, sessionId);
      }

      pickerOpen = false;
      await onOwnerChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to update session owner"), "error");
    } finally {
      busy = false;
    }
  }

  async function handleDetach(ev: MouseEvent) {
    ev.stopPropagation();

    if (!owner || busy) {
      return;
    }

    busy = true;

    try {
      if (owner.owner_kind === "topic") {
        await detachSessionFromTopic(owner.owner_id, sessionId);
      } else {
        await detachSessionFromBriefing(owner.owner_id, sessionId);
      }

      await onOwnerChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to detach session"), "error");
    } finally {
      busy = false;
    }
  }

  async function handleOpenTopic(ev: MouseEvent) {
    ev.stopPropagation();

    if (busy) {
      return;
    }

    busy = true;

    try {
      const title = sessionName ? `Session: ${sessionName}` : "";
      const briefId = owner?.owner_kind === "briefing" ? owner.owner_id : "";
      const res = await createTopicForSession(sessionId, "general", title, briefId);
      await onOwnerChanged?.();

      if (res.topic?.id) {
        appStore.navigate(`#chat/${encodeURIComponent(res.topic.channel_id || "general")}?topic=${encodeURIComponent(res.topic.id)}`);
      }
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to open topic"), "error");
    } finally {
      busy = false;
    }
  }
</script>

<div class="flex flex-wrap items-center gap-1.5 text-[11px] min-w-0">
  {#if owner?.owner_kind === "topic"}
    <button
      type="button"
      class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-border bg-surface-alt text-accent-text font-mono cursor-pointer max-w-[180px] truncate"
      title={owner.topic_title || ownerLabel}
      onclick={(ev) => {
        ev.stopPropagation();
        focusOwnedTopic();
      }}
    >
      {ownerLabel}
    </button>
  {:else if owner?.owner_kind === "briefing"}
    <span
      class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-warn-border bg-warn-soft/50 text-warn-text max-w-[200px] truncate"
      title={ownerLabel}
    >
      {ownerLabel}
    </span>
  {:else}
    <span class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-border-subtle bg-surface-alt/40 text-text-soft">
      Standalone
    </span>
  {/if}

  {#if !isClosed}
    {#if owner?.owner_kind !== "topic"}
      <button type="button" class="btn px-1.5 py-[1px] text-[10.5px]" disabled={busy} onclick={handleOpenTopic}>
        Open topic
      </button>
    {/if}
    <button type="button" class="btn px-1.5 py-[1px] text-[10.5px]" disabled={busy} onclick={togglePicker}>
      {owner ? "Move…" : "Attach…"}
    </button>
    {#if owner}
      <button type="button" class="btn px-1.5 py-[1px] text-[10.5px]" disabled={busy} onclick={handleDetach}>
        Detach
      </button>
    {/if}
  {/if}
</div>

{#if pickerOpen}
  <fieldset class="border-0 p-0 m-0 flex flex-wrap items-center gap-1.5 text-[11px]" aria-label="Session owner picker">
    {#if loadingTargets}
      <span class="text-text-soft">Loading targets…</span>
    {:else if topics.length === 0 && briefings.length === 0}
      <span class="text-text-soft">No open topics or briefings</span>
    {:else}
      <select
        class="min-w-0 max-w-[200px] rounded border border-border-strong bg-bg px-1.5 py-0.5 text-[11px] text-text"
        bind:value={selectedTarget}
        onclick={(ev) => ev.stopPropagation()}
      >
        {#if topics.length > 0}
          <optgroup label="Open Topics">
            {#each topics as t (t.id)}
              <option value={`topic:${t.id}`}>${t.slug || t.id} — {t.title}</option>
            {/each}
          </optgroup>
        {/if}
        {#if briefings.length > 0}
          <optgroup label="Active Briefings">
            {#each briefings as b (b.digest_id)}
              <option value={`briefing:${b.digest_id}`}>{b.headline || b.title || b.digest_id}</option>
            {/each}
          </optgroup>
        {/if}
      </select>
      <button type="button" class="btn px-2 py-[1px] text-[10.5px]" disabled={busy} onclick={applySelection}>
        Save
      </button>
    {/if}
    <button
      type="button"
      class="btn px-1.5 py-[1px] text-[10.5px]"
      onclick={(ev) => {
        ev.stopPropagation();
        pickerOpen = false;
      }}
    >
      Cancel
    </button>
  </fieldset>
{/if}
