<script lang="ts">
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import { readErrorMessage } from "../../lib/decode";
  import { postDigestAction } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import { TEXTAREA_CLS } from "../../lib/uiClasses";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    item: BriefingItem;
    initialDirection?: "lower" | "higher";
    onDone?: () => Promise<void> | void;
  }

  let { item, initialDirection = "lower", onDone }: Props = $props();

  const lowerPresets = [
    {
      id: "promo",
      label: "Promo / Ad",
      rule: "Rank promotions, deals, and advertisements as low priority.",
    },
    {
      id: "routine",
      label: "Routine update",
      rule: "Rank routine status pings and housekeeping updates as low priority.",
    },
    {
      id: "off_topic",
      label: "Off-topic",
      rule: "Rank off-topic announcements unrelated to my active work as low priority.",
    },
  ] as const;

  const higherPresets = [
    {
      id: "needs_attention",
      label: "Needs my attention",
      rule: "Rank items like this high priority when they require my reply or decision.",
    },
    {
      id: "key_project",
      label: "Key project",
      rule: "Rank updates about this project or sender higher in my briefings.",
    },
  ] as const;

  let direction = $state<"lower" | "higher">("lower");
  let reasonCategory = $state<string>("promo");
  let policyRule = $state("Rank promotions, deals, and advertisements as low priority.");
  let saving = $state(false);
  let errorMsg = $state("");
  let initializedDir = false;

  $effect(() => {
    if (!initializedDir) {
      initializedDir = true;

      if (initialDirection === "higher") {
        setDirection("higher");
      }
    }
  });

  const presets = $derived(direction === "higher" ? higherPresets : lowerPresets);

  function setDirection(next: "lower" | "higher") {
    direction = next;
    const first = next === "higher" ? higherPresets[0] : lowerPresets[0];
    reasonCategory = first.id;
    policyRule = first.rule;
  }

  function selectPreset(preset: { id: string; rule: string }) {
    reasonCategory = preset.id;
    policyRule = preset.rule;
  }

  async function submitRank(ev: Event) {
    ev.preventDefault();

    if (saving) {
      return;
    }

    saving = true;
    errorMsg = "";

    try {
      const cleanRule = policyRule.trim();
      const presetLabel = presets.find((p) => p.id === reasonCategory)?.label ?? reasonCategory;
      const action = direction === "higher" ? "rank_higher" : "rank_lower";

      await postDigestAction(item.digest_id, action, {
        channelId: item.channel_id,
        noiseCategory: reasonCategory,
        policyRule: cleanRule,
        note: cleanRule || presetLabel,
      });
      appStore.closeModal();
      appStore.toast(
        direction === "higher"
          ? "Ranked higher & updated triage preferences"
          : "Ranked lower & updated triage preferences",
        "ok",
      );
      await onDone?.();
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<form class="flex flex-col gap-3 text-xs" onsubmit={(ev) => void submitRank(ev)}>
  {#if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {/if}

  <div class="text-text-muted break-words">
    Card: <strong class="text-text">{item.brief_line || item.title}</strong>
  </div>

  <div class="flex flex-col gap-1.5">
    <span class="text-[11px] font-medium text-text-muted">Adjust priority ranking</span>
    <div class="flex flex-wrap gap-1.5">
      <button
        type="button"
        class={`btn btn-sm ${direction === "lower" ? "btn-primary" : ""}`}
        onclick={() => setDirection("lower")}
      >
        Rank lower
      </button>
      <button
        type="button"
        class={`btn btn-sm ${direction === "higher" ? "btn-primary" : ""}`}
        onclick={() => setDirection("higher")}
      >
        Rank higher
      </button>
    </div>
  </div>

  <div class="flex flex-col gap-1.5">
    <span class="text-[11px] font-medium text-text-muted">Quick reason</span>
    <div class="flex flex-wrap gap-1.5">
      {#each presets as preset (preset.id)}
        <button
          type="button"
          class={`btn btn-sm ${reasonCategory === preset.id ? "btn-primary" : ""}`}
          onclick={() => selectPreset(preset)}
        >
          {preset.label}
        </button>
      {/each}
    </div>
  </div>

  <label class="flex flex-col gap-1">
    <span class="text-[11px] font-medium text-text-muted">
      Ranking preference (pinned under <code>## Always Follow</code> in <code>TRIAGE_POLICY.md</code>)
    </span>
    <textarea
      class={`${TEXTAREA_CLS} min-h-[76px] text-xs`}
      aria-label="Editorial triage ranking preference"
      placeholder={direction === "higher"
        ? "e.g. Rank deploy alerts and client messages as high priority."
        : "e.g. Rank promotions, ads, and routine status pings as low priority."}
      bind:value={policyRule}
    ></textarea>
  </label>

  <div class="flex justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>
      Cancel
    </button>
    <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>
      {saving ? "Saving…" : direction === "higher" ? "Rank Higher & Save" : "Rank Lower & Save"}
    </button>
  </div>
</form>
