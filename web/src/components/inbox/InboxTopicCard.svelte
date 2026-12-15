<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import { resolveTopicTone } from "../../lib/chat/topics";
  import { sourceBadgeVariant } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { ChatTopic } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";

  interface Props {
    topic: ChatTopic;
    expanded: boolean;
    onToggleExpanded: () => void;
    onNavigate: (hash: string) => void;
    onRefresh: () => Promise<void>;
  }

  let { topic, expanded, onToggleExpanded, onNavigate, onRefresh }: Props = $props();

  let busy = $state(false);

  const topicId = $derived(topic.topic_id || topic.id || "");
  const tone = $derived(resolveTopicTone(topicId));

  const chatHash = $derived(
    `#chat/${encodeURIComponent(topic.channel_id || "general")}?topic=${encodeURIComponent(topicId)}`
  );

  const menuHeader = $derived(
    topic.mute_target ? `Topic actions · source: ${topic.mute_target}` : "Topic actions"
  );

  const resolveMenuItems = $derived.by(() => {
    const items: ActionSplitItem[] = [
      {
        id: "defer-4h",
        label: "Defer 4h",
        description: "Hide this topic from Inbox for 4h without muting future events",
        onSelect: () => actTopic("defer", 4),
      },
      {
        id: "defer-24h",
        label: "Defer 24h",
        description: "Hide this topic from Inbox for 24h without muting future events",
        onSelect: () => actTopic("defer", 24),
      },
    ];

    if (topic.can_mute) {
      items.push(
        {
          id: "snooze-4h",
          label: "Snooze matching events (4h)",
          description: topic.mute_target
            ? `Global 4h mute for ${topic.mute_target} (all events)`
            : "Global 4h mute for matching events",
          onSelect: () => actTopic("snooze", 4),
        },
        {
          id: "mute",
          label: topic.mute_label || "Mute matching events",
          description: topic.mute_target
            ? `Global permanent mute for ${topic.mute_target} (all events)`
            : "Global permanent mute for matching events",
          variant: "danger",
          onSelect: () => actTopic("mute"),
        },
      );
    }

    return items;
  });

  async function actTopic(action: string, hours = 0) {
    if (!topicId || busy) {
      return;
    }

    busy = true;

    try {
      await api("POST", `/v1/assistant/attention/topics/${encodeURIComponent(topicId)}/action`, {
        action,
        hours,
      });

      if (action === "defer") {
        appStore.toast(hours > 0 ? `Deferred topic for ${hours}h` : "Deferred topic", "ok");
      }

      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Topic action failed", "error");
    } finally {
      busy = false;
    }
  }
</script>

<article
  class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card shrink-0 min-w-0 overflow-hidden data-[topic-tone]:border-l-[3.5px] data-[topic-tone]:border-l-topic-accent"
  data-topic-tone={tone >= 0 ? String(tone) : undefined}
>
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      <Badge text={topic.source || "ops"} variant={sourceBadgeVariant(topic.source)} />
      <button
        type="button"
        class="flex items-center gap-1.5 min-w-0 max-w-full text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
        aria-expanded={expanded}
        onclick={onToggleExpanded}
      >
        <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
        <span class={expanded ? "min-w-0 wrap-anywhere break-words" : "min-w-0 truncate"}>
          {topic.title || topic.slug || topicId}
        </span>
      </button>
    </div>
    <span class="text-xs text-text-soft min-w-0 max-w-full wrap-anywhere break-words">
      #{topic.channel_id || "general"} · {relTime(topic.updated_at)}
    </span>
  </div>

  {#if expanded}
    {#if topic.summary}
      <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-4">
        {topic.summary}
      </div>
    {/if}

    <div class="flex flex-wrap items-center gap-2 mt-0.5">
      <button
        type="button"
        class="btn btn-sm btn-primary"
        onclick={() => onNavigate(chatHash)}
      >
        Open
      </button>
      <ActionSplitButton
        label="Done"
        disabled={busy}
        {menuHeader}
        items={resolveMenuItems}
        onPrimary={() => actTopic("done")}
      />
    </div>
  {:else if topic.summary}
    <div class="text-xs text-text-soft min-w-0 truncate">{topic.summary}</div>
  {/if}
</article>
