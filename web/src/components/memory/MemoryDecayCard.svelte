<script lang="ts">
  import { untrack } from "svelte";
  import {
    type DecayConfig,
    saveDecayConfig,
    triggerDecaySweep,
  } from "../../lib/memory";
  import { MEMORY_KINDS } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Section from "../Section.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    decayConfig: DecayConfig | null;
    onUpdated: () => Promise<void>;
  }

  let { decayConfig, onUpdated }: Props = $props();

  let activeThreshold = $state(untrack(() => decayConfig?.active_threshold ?? 0.35));
  let dormantThreshold = $state(untrack(() => decayConfig?.dormant_threshold ?? 0.1));
  let reinforceStep = $state(untrack(() => decayConfig?.reinforce_step ?? 0.25));
  let stabilityGrowth = $state(untrack(() => decayConfig?.stability_growth ?? 1.5));
  let maxStabilityDays = $state(untrack(() => decayConfig?.max_stability_days ?? 365));
  let faultStrengthMult = $state(untrack(() => decayConfig?.fault_strength_mult ?? 0.5));
  let faultStabilityMult = $state(untrack(() => decayConfig?.fault_stability_mult ?? 0.5));

  let kindDays = $state<Record<string, number>>(
    untrack(() => ({ ...(decayConfig?.kind_stability_days || {}) })),
  );

  let busy = $state(false);

  $effect(() => {
    if (!decayConfig) {
      return;
    }

    activeThreshold = decayConfig.active_threshold;
    dormantThreshold = decayConfig.dormant_threshold;
    reinforceStep = decayConfig.reinforce_step;
    stabilityGrowth = decayConfig.stability_growth;
    maxStabilityDays = decayConfig.max_stability_days;
    faultStrengthMult = decayConfig.fault_strength_mult;
    faultStabilityMult = decayConfig.fault_stability_mult;
    kindDays = { ...(decayConfig.kind_stability_days || {}) };
  });

  async function handleSave(ev: SubmitEvent) {
    ev.preventDefault();

    if (busy) {
      return;
    }

    busy = true;

    try {
      await saveDecayConfig({
        active_threshold: Number(activeThreshold),
        dormant_threshold: Number(dormantThreshold),
        reinforce_step: Number(reinforceStep),
        stability_growth: Number(stabilityGrowth),
        max_stability_days: Number(maxStabilityDays),
        fault_strength_mult: Number(faultStrengthMult),
        fault_stability_mult: Number(faultStabilityMult),
        kind_stability_days: kindDays,
      });
      appStore.toast("Saved decay policy", "ok");
      await onUpdated();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save decay config", "error");
    } finally {
      busy = false;
    }
  }

  async function handleSweep() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      const rep = await triggerDecaySweep();
      appStore.toast(
        `Decay sweep evaluated ${rep.evaluated}: ${rep.demoted_dormant} dormant, ${rep.archived} archived`,
        "ok",
      );
      await onUpdated();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Decay sweep failed", "error");
    } finally {
      busy = false;
    }
  }
</script>

<Section title="Activation Decay & Spaced Reinforcement">
  <Card>
    <form class="grid gap-3" onsubmit={handleSave}>
      <div class="grid grid-cols-4 gap-2.5 max-md:grid-cols-2">
        <label class="grid gap-1 text-xs">
          <span class="text-text-soft">Active Threshold</span>
          <input type="number" step="0.05" min="0.05" max="1" bind:value={activeThreshold} />
        </label>
        <label class="grid gap-1 text-xs">
          <span class="text-text-soft">Dormant Threshold</span>
          <input type="number" step="0.05" min="0.01" max="0.9" bind:value={dormantThreshold} />
        </label>
        <label class="grid gap-1 text-xs">
          <span class="text-text-soft">Stability Growth</span>
          <input type="number" step="0.1" min="1" max="5" bind:value={stabilityGrowth} />
        </label>
        <label class="grid gap-1 text-xs">
          <span class="text-text-soft">Max Stability (days)</span>
          <input type="number" step="1" min="7" max="3650" bind:value={maxStabilityDays} />
        </label>
      </div>

      <div class="grid grid-cols-4 gap-2 max-md:grid-cols-2">
        {#each MEMORY_KINDS as kind (kind)}
          <label class="grid gap-1 text-xs">
            <span class="text-text-soft font-mono">{`${kind} (days)`}</span>
            <input
              type="number"
              min="1"
              max="3650"
              value={kindDays[kind] ?? 60}
              oninput={(e) => {
                const v = Number((e.currentTarget as HTMLInputElement).value);
                kindDays = { ...kindDays, [kind]: Number.isFinite(v) && v > 0 ? v : 60 };
              }}
            />
          </label>
        {/each}
      </div>

      <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
        <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleSweep()}>
          Run Decay Sweep Now
        </button>
        {#if appStore.isAdmin}
          <button type="submit" class="btn btn-sm btn-primary" disabled={busy}>
            Save Decay Policy
          </button>
        {/if}
      </div>
    </form>
  </Card>
</Section>
