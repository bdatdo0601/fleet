<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { MuteRule } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";

  interface Props {
    mutes: MuteRule[];
    onRefresh: () => Promise<void>;
  }

  let { mutes, onRefresh }: Props = $props();

  let busyMap = $state<Record<string, boolean>>({});

  async function unmuteRule(rule: MuteRule) {
    if (busyMap[rule.id]) {
      return;
    }

    busyMap = { ...busyMap, [rule.id]: true };

    try {
      await api("DELETE", `/v1/assistant/mutes/${encodeURIComponent(rule.id)}`);
      appStore.toast("Mute removed", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove mute", "error");
    } finally {
      const next = { ...busyMap };
      delete next[rule.id];
      busyMap = next;
    }
  }

  const cardItemCls =
    "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0";
</script>

{#if mutes.length > 0}
  <Section title={`Active Mutes (${mutes.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each mutes as rule (rule.id)}
        {@const muteBusy = Boolean(busyMap[rule.id])}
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
            <div
              class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4"
            >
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
