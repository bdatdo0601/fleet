<script lang="ts">
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import { readErrorMessage } from "../../lib/decode";
  import { postDigestAction } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import { TEXTAREA_CLS } from "../../lib/uiClasses";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    item: BriefingItem;
    onDone?: () => Promise<void> | void;
  }

  let { item, onDone }: Props = $props();

  const presets = [
    {
      id: "promo",
      label: "Promo / Ad",
      rule: "Never surface promotions, deals, or advertisements.",
    },
    {
      id: "off_topic",
      label: "Off-topic",
      rule: "Skip off-topic announcements unrelated to my active work.",
    },
    {
      id: "too_noisy",
      label: "Too noisy",
      rule: "Suppress routine low-signal updates from this source.",
    },
  ] as const;

  let noiseCategory = $state("promo");
  let policyRule = $state("Never surface promotions, deals, or advertisements.");
  let muteSource = $state(false);
  let saving = $state(false);
  let errorMsg = $state("");

  function selectPreset(preset: (typeof presets)[number]) {
    noiseCategory = preset.id;
    policyRule = preset.rule;
  }

  async function submitNoise(ev: Event) {
    ev.preventDefault();

    if (saving) {
      return;
    }

    saving = true;
    errorMsg = "";

    try {
      const cleanRule = policyRule.trim();
      const presetLabel = presets.find((p) => p.id === noiseCategory)?.label ?? noiseCategory;

      await postDigestAction(item.digest_id, "mark_noise", {
        channelId: item.channel_id,
        noiseCategory,
        policyRule: cleanRule,
        muteSource,
        note: cleanRule || presetLabel,
      });
      appStore.closeModal();
      appStore.toast("Marked noise & taught triage", "ok");
      await onDone?.();
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<form class="flex flex-col gap-3 text-xs" onsubmit={(ev) => void submitNoise(ev)}>
  {#if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {/if}

  <div class="text-text-muted break-words">
    Card: <strong class="text-text">{item.brief_line || item.title}</strong>
  </div>

  <div class="flex flex-col gap-1.5">
    <span class="text-[11px] font-medium text-text-muted">Quick reason</span>
    <div class="flex flex-wrap gap-1.5">
      {#each presets as preset (preset.id)}
        <button
          type="button"
          class={`btn btn-sm ${noiseCategory === preset.id ? "btn-primary" : ""}`}
          onclick={() => selectPreset(preset)}
        >
          {preset.label}
        </button>
      {/each}
    </div>
  </div>

  <label class="flex flex-col gap-1">
    <span class="text-[11px] font-medium text-text-muted">
      Plain-English rule (pinned under <code>## Always Follow</code> in <code>TRIAGE_POLICY.md</code>)
    </span>
    <textarea
      class={`${TEXTAREA_CLS} min-h-[76px] text-xs`}
      aria-label="Editorial triage rule"
      placeholder="e.g. Never show promotions, ads, or sponsored newsletters."
      bind:value={policyRule}
    ></textarea>
  </label>

  <label class="flex items-center gap-2 cursor-pointer text-text-muted">
    <input type="checkbox" bind:checked={muteSource} />
    <span>Also mute this sender/source (Stage 0 rule)</span>
  </label>

  <div class="flex justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>
      Cancel
    </button>
    <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>
      {saving ? "Saving…" : "Mark Noise & Save"}
    </button>
  </div>
</form>
