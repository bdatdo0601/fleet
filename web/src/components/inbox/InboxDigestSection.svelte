<script lang="ts">
  import { tick } from "svelte";
  import { api, relTime } from "../../lib/api";
  import { sourceBadgeVariant } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { DigestItem, MuteRule } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";

  interface Props {
    digest: DigestItem[];
    mutes: MuteRule[];
    showMutes: boolean;
    onNavigate: (hash: string) => void;
    onRefresh: () => Promise<void>;
  }

  let { digest, mutes, showMutes, onNavigate, onRefresh }: Props = $props();

  let busyMap = $state<Record<string, boolean>>({});
  let escalateOpen = $state<Record<string, boolean>>({});
  let escalateChannel = $state<Record<string, string>>({});
  let escalateNote = $state<Record<string, string>>({});
  const noteInputEls = new Map<string, HTMLTextAreaElement>();

  function setBusy(key: string, on: boolean) {
    const next = { ...busyMap };

    if (on) {
      next[key] = true;
    } else {
      delete next[key];
    }

    busyMap = next;
  }

  function getEscalateChannel(item: DigestItem) {
    return escalateChannel[item.id] ?? (item.target_channel === "work" ? "work" : "general");
  }

  function toggleEscalate(item: DigestItem) {
    const nextOpen = !escalateOpen[item.id];
    escalateOpen = { ...escalateOpen, [item.id]: nextOpen };

    if (nextOpen) {
      if (!(item.id in escalateChannel)) {
        escalateChannel = {
          ...escalateChannel,
          [item.id]: item.target_channel === "work" ? "work" : "general",
        };
      }

      void tick().then(() => {
        noteInputEls.get(item.id)?.focus();
      });
    }
  }

  async function escalateDigest(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const ch = getEscalateChannel(item) || "general";
      const note = (escalateNote[item.id] || "").trim();

      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/digest/${encodeURIComponent(item.id)}/escalate`,
        { channel_id: ch, note }
      );

      appStore.toast(`Escalated to #${res?.channel_id || ch}`, "ok");
      await onRefresh();

      if (res?.topic_id) {
        onNavigate(
          `#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`
        );
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to escalate digest item", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function dismissDigest(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/dismiss`);
      appStore.toast("Dismissed digest item", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to dismiss digest item", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function unmuteRule(rule: MuteRule) {
    const key = `mute:${rule.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("DELETE", `/v1/assistant/mutes/${encodeURIComponent(rule.id)}`);
      appStore.toast("Mute removed", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove mute", "error");
    } finally {
      setBusy(key, false);
    }
  }

  function trackNoteEl(node: HTMLTextAreaElement, id: string) {
    noteInputEls.set(id, node);

    return {
      destroy() {
        noteInputEls.delete(id);
      },
    };
  }

  const cardItemCls =
    "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0";
</script>

{#if digest.length > 0}
  <Section title={`Digest (${digest.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each digest as item (item.id)}
        {@const digBusy = Boolean(busyMap[`dig:${item.id}`])}
        {@const isEscOpen = Boolean(escalateOpen[item.id])}
        {@const metaParts = [item.source || "", relTime(item.updated_at || item.created_at)].filter(Boolean)}
        <article class={cardItemCls}>
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge
                text={item.category || item.source || "digest"}
                variant={sourceBadgeVariant(item.source || item.category)}
              />
              {#if (item.event_count || 0) > 1}
                <Badge text={`${item.event_count} events`} variant="neutral" />
              {/if}
              <strong>{item.title || item.id}</strong>
            </div>
            <span class="text-xs text-text-soft">{metaParts.join(" · ")}</span>
          </div>
          {#if item.summary}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {item.summary}
            </div>
          {/if}
          {#if Array.isArray(item.bullets) && item.bullets.length > 0}
            <ul class="mt-1.5 mr-0 mb-2 ml-[18px] p-0 list-disc text-[13px] text-text-muted [&_li]:mb-[3px]">
              {#each item.bullets as bullet, idx (`${idx}:${String(bullet)}`)}
                <li>{String(bullet)}</li>
              {/each}
            </ul>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            <button
              type="button"
              class="btn btn-sm btn-primary"
              disabled={digBusy}
              onclick={() => toggleEscalate(item)}
            >
              Escalate
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={digBusy}
              onclick={() => void dismissDigest(item)}
            >
              Dismiss
            </button>
          </div>
          <div
            class={`${isEscOpen ? "" : "hidden "}mt-2.5 px-3 py-2.5 border border-border-subtle rounded-[10px] bg-surface-alt flex flex-col gap-2`}
          >
            <div class="flex items-center gap-2 flex-wrap">
              <span class="text-xs text-text-soft">Escalate to:</span>
              <select
                class="px-2 py-1 text-xs"
                aria-label="Target channel"
                value={getEscalateChannel(item)}
                onchange={(e) => {
                  escalateChannel = { ...escalateChannel, [item.id]: e.currentTarget.value };
                }}
              >
                <option value="general">#general</option>
                <option value="work">#work</option>
              </select>
            </div>
            <textarea
              use:trackNoteEl={item.id}
              class="w-full resize-y min-h-[54px]"
              placeholder="Optional prompt/instructions (e.g., focus only on one item or ask assistant to investigate)..."
              value={escalateNote[item.id] ?? ""}
              oninput={(e) => {
                escalateNote = { ...escalateNote, [item.id]: e.currentTarget.value };
              }}
              onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void escalateDigest(item))}
            ></textarea>
            <div class="flex items-center gap-2 flex-wrap">
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={digBusy}
                onclick={() => void escalateDigest(item)}
              >
                Send to Assistant
              </button>
              <button
                type="button"
                class="btn btn-sm"
                disabled={digBusy}
                onclick={() => {
                  escalateOpen = { ...escalateOpen, [item.id]: false };
                }}
              >
                Cancel
              </button>
            </div>
          </div>
        </article>
      {/each}
    </div>
  </Section>
{/if}

{#if mutes.length > 0 && showMutes}
  <Section title={`Active Mutes (${mutes.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each mutes as rule (rule.id)}
        {@const muteBusy = Boolean(busyMap[`mute:${rule.id}`])}
        {@const target = [
          rule.pattern ? `pattern:${rule.pattern}` : "",
          rule.subject || "",
          rule.actor ? `actor:${rule.actor}` : "",
        ]
          .filter(Boolean)
          .join(" · ")}
        {@const expiryText = rule.until ? `Snoozed until ${relTime(rule.until)}` : "Permanent mute"}
        <article class={cardItemCls}>
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge text={rule.until ? "Snooze" : "Muted"} variant="neutral" />
              <strong>{target || rule.id}</strong>
            </div>
            <span class="text-xs text-text-soft">{expiryText}</span>
          </div>
          {#if rule.reason}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {rule.reason}
            </div>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            <button
              type="button"
              class="btn btn-sm"
              disabled={muteBusy}
              onclick={() => void unmuteRule(rule)}
            >
              Unmute
            </button>
          </div>
        </article>
      {/each}
    </div>
  </Section>
{/if}
