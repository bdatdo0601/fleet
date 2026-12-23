<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import {
    type DecayConfig,
    type MemoryContextResponse,
    type MemoryRevision,
    type ReflectorStatus,
    type ReflectReport,
    reflectorStateBadge,
    triggerReflectNow,
  } from "../../lib/memory";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import MemoryDecayCard from "./MemoryDecayCard.svelte";
  import { openMemoryDetailModal } from "./MemoryDetailModal.svelte";

  interface Props {
    revisions: MemoryRevision[];
    activityLoading: boolean;
    activityError: string;
    reflectorStatus: ReflectorStatus | null;
    reflectorLoading: boolean;
    reflectorError: string;
    reflectReports: ReflectReport[] | null;
    decayConfig: DecayConfig | null;
    repoChoices: string[];
    ctxMode: "coding" | "assistant";
    ctxChannel: string;
    ctxRepo: string;
    ctxDevice: string;
    ctxResult: MemoryContextResponse | null;
    ctxLoading: boolean;
    onPreviewContext: () => void;
    onRefresh: () => Promise<void>;
    onReportsChange: (reports: ReflectReport[]) => void;
  }

  let {
    revisions,
    activityLoading,
    activityError,
    reflectorStatus,
    reflectorLoading,
    reflectorError,
    reflectReports,
    decayConfig,
    repoChoices,
    ctxMode = $bindable(),
    ctxChannel = $bindable(),
    ctxRepo = $bindable(),
    ctxDevice = $bindable(),
    ctxResult,
    ctxLoading,
    onPreviewContext,
    onRefresh,
    onReportsChange,
  }: Props = $props();

  let provider = $state("openrouter");
  let model = $state("");
  let observerModel = $state("");
  let baseUrl = $state("");
  let apiKey = $state("");
  let reflectThreshold = $state(6000);
  let zdr = $state(false);
  let busy = $state(false);
  let formSynced = $state(false);

  $effect(() => {
    if (!reflectorStatus || formSynced) {
      return;
    }

    provider = reflectorStatus.provider || "openrouter";
    model = reflectorStatus.model || "";
    observerModel = reflectorStatus.observer_model || "";
    baseUrl = reflectorStatus.base_url || "";
    reflectThreshold = reflectorStatus.reflect_token_threshold || 6000;
    zdr = Boolean(reflectorStatus.zdr);
    formSynced = true;
  });

  async function handleRevert(rev: MemoryRevision) {
    const ok = await appStore.confirmDialog(
      "Revert Memory?",
      `Restore ${rev.scope}/${rev.key} to revision r${rev.revision}?`,
      "Revert",
    );

    if (!ok) {
      return;
    }

    busy = true;

    try {
      await api("POST", "/v1/memory/revert", {
        scope: rev.scope,
        key: rev.key,
        revision: rev.revision,
      });
      appStore.toast(`Reverted ${rev.scope}/${rev.key} to r${rev.revision}`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Revert failed", "error");
    } finally {
      busy = false;
    }
  }

  async function handleSaveReflector(ev: SubmitEvent) {
    ev.preventDefault();

    if (busy) {
      return;
    }

    busy = true;

    try {
      await api("POST", "/v1/memory/reflector", {
        enabled: true,
        provider,
        model: model.trim(),
        observer_model: observerModel.trim(),
        base_url: baseUrl.trim(),
        api_key: apiKey.trim(),
        reflect_token_threshold: Number(reflectThreshold) || 6000,
        zdr,
        test: true,
      });
      apiKey = "";
      appStore.toast("Reflector configuration saved and verified", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save reflector", "error");
    } finally {
      busy = false;
    }
  }

  async function handleDisableReflector() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await api("POST", "/v1/memory/reflector", { disable: true });
      appStore.toast("Reflector disabled", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to disable reflector", "error");
    } finally {
      busy = false;
    }
  }

  async function handleRunReflect() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      const res = await triggerReflectNow("");
      onReportsChange(res.reports || []);
      const count = (res.reports || []).length;
      appStore.toast(`Reflector ran on ${count} scope(s)`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Reflector run failed", "error");
    } finally {
      busy = false;
    }
  }
</script>

<div class="grid gap-4 min-w-0">
  <Section title="Recent Activity & 1-Click Undo">
    {#if activityError}
      <AlertBanner variant="danger" role="alert">{activityError}</AlertBanner>
    {:else if activityLoading && revisions.length === 0}
      <EmptyState description="Loading memory activity…" />
    {:else if revisions.length === 0}
      <EmptyState description="No memory revisions recorded yet." />
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Node</th>
              <th class={TABLE_TH_CLS}>Rev</th>
              <th class={TABLE_TH_CLS}>Status</th>
              <th class={TABLE_TH_CLS}>Source</th>
              <th class={TABLE_TH_CLS}>Reason</th>
              <th class={TABLE_TH_CLS}>When</th>
              <th class={TABLE_TH_CLS}></th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each revisions.slice(0, 30) as rev (`${rev.scope}/${rev.key}:${rev.revision}:${rev.created_at}`)}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS}>
                  <button
                    type="button"
                    class="font-mono text-xs text-accent-text hover:underline cursor-pointer bg-transparent border-0 p-0 text-left"
                    onclick={() => void openMemoryDetailModal(rev.scope, rev.key, onRefresh)}
                  >
                    {`${rev.scope}/${rev.key}`}
                  </button>
                </td>
                <td class={`${TABLE_TD_CLS} font-mono text-xs`}>{`r${rev.revision}`}</td>
                <td class={TABLE_TD_CLS}>
                  <Badge text={rev.status} variant={rev.status === "active" ? "ok" : "neutral"} />
                </td>
                <td class={`${TABLE_TD_CLS} text-xs`}>{rev.source}</td>
                <td class={`${TABLE_TD_CLS} text-xs text-text-soft`}>{rev.reason || "—"}</td>
                <td class={`${TABLE_TD_CLS} text-xs text-text-soft`}>{relTime(rev.created_at)}</td>
                <td class={TABLE_TD_CLS}>
                  <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleRevert(rev)}>
                    Revert
                  </button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Section>

  <Section title="Cache-Stable Prompt Prefix Preview">
    <Card className="grid gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <select class="w-auto min-w-[130px]" aria-label="Context mode" bind:value={ctxMode}>
          <option value="assistant">Assistant</option>
          <option value="coding">Coding Agent</option>
        </select>
        {#if ctxMode === "assistant"}
          <input type="text" class="w-[160px]" aria-label="Channel" placeholder="general" bind:value={ctxChannel} />
        {:else}
          <select class="w-auto min-w-[150px]" aria-label="Repository" bind:value={ctxRepo}>
            <option value="">No repo</option>
            {#each repoChoices as r (r)}
              <option value={r}>{r}</option>
            {/each}
          </select>
          <input type="text" class="w-[160px]" aria-label="Device" placeholder="device" bind:value={ctxDevice} />
        {/if}
        <button type="button" class="btn btn-sm btn-primary" disabled={ctxLoading} onclick={onPreviewContext}>
          {ctxLoading ? "Rendering…" : "Preview Prefix"}
        </button>
        {#if ctxResult}
          <span class="text-xs text-text-soft">
            {`${ctxResult.pinned_count} pinned · ${ctxResult.active_count} active · ${ctxResult.observation_count} obs`}
          </span>
        {/if}
      </div>
      {#if ctxResult}
        <pre class="m-0 p-3 rounded-[8px] bg-surface-alt border border-border-subtle text-xs font-mono whitespace-pre-wrap overflow-x-auto max-h-[300px]">{ctxResult.rendered || "(empty memory prefix)"}</pre>
      {/if}
    </Card>
  </Section>

  <Section title="Reflector & Observer Engine">
    {#if reflectorError}
      <AlertBanner variant="danger" role="alert">{reflectorError}</AlertBanner>
    {:else if reflectorLoading && !reflectorStatus}
      <EmptyState description="Loading reflector status…" />
    {:else}
      {@const badge = reflectorStatus ? reflectorStateBadge(reflectorStatus) : { text: "Unknown", variant: "neutral" as const }}
      <Card className="grid gap-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-2">
            <Badge text={badge.text} variant={badge.variant} />
            {#if reflectorStatus?.model}
              <span class="font-mono text-xs text-text-soft">{reflectorStatus.model}</span>
            {/if}
            {#if reflectorStatus?.last_run_at}
              <span class="text-xs text-text-soft">{`Last run ${relTime(reflectorStatus.last_run_at)}`}</span>
            {/if}
          </div>
          <button type="button" class="btn btn-sm btn-primary" disabled={busy} onclick={() => void handleRunReflect()}>
            Run Reflector Now
          </button>
        </div>

        {#if reflectorStatus?.last_error}
          <AlertBanner variant="danger" role="alert">{reflectorStatus.last_error}</AlertBanner>
        {/if}

        {#if reflectReports && reflectReports.length > 0}
          <div class="grid gap-1.5">
            {#each reflectReports as rep (rep.scope)}
              <div class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-[8px] bg-surface-alt border border-border-subtle text-xs">
                <span class="font-mono font-semibold">{rep.scope}</span>
                <span class="text-text-soft">
                  {`${rep.observations_read} obs → +${rep.nodes_created} created, ${rep.nodes_updated} updated${rep.contradictions_found ? `, ${rep.contradictions_found} conflict(s)` : ""}`}
                </span>
              </div>
            {/each}
          </div>
        {/if}

        {#if appStore.isAdmin}
          <form class="grid gap-2.5 border-t border-border-subtle pt-3" onsubmit={handleSaveReflector}>
            <div class="grid grid-cols-3 gap-2.5 max-md:grid-cols-1">
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">Provider</span>
                <select bind:value={provider}>
                  <option value="openrouter">OpenRouter</option>
                  <option value="openai">OpenAI Compatible</option>
                  <option value="ollama">Ollama (Local)</option>
                </select>
              </label>
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">Reflector Model</span>
                <input type="text" placeholder="anthropic/claude-sonnet-4" bind:value={model} />
              </label>
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">Observer Model (optional)</span>
                <input type="text" placeholder="defaults to reflector model" bind:value={observerModel} />
              </label>
            </div>
            <div class="grid grid-cols-3 gap-2.5 max-md:grid-cols-1">
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">Base URL (optional)</span>
                <input type="text" placeholder="https://openrouter.ai/api/v1" bind:value={baseUrl} />
              </label>
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">API Key {reflectorStatus?.api_key_hint ? `(${reflectorStatus.api_key_hint})` : ""}</span>
                <input type="password" placeholder="leave blank to keep existing" bind:value={apiKey} />
              </label>
              <label class="grid gap-1 text-xs">
                <span class="text-text-soft">Reflect Token Threshold</span>
                <input type="number" min="500" max="100000" step="500" bind:value={reflectThreshold} />
              </label>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <label class="inline-flex items-center gap-1.5 text-xs cursor-pointer">
                <input type="checkbox" bind:checked={zdr} />
                <span>Require Zero Data Retention (OpenRouter ZDR)</span>
              </label>
              <div class="flex items-center gap-1.5">
                {#if reflectorStatus?.enabled}
                  <button type="button" class="btn btn-sm btn-danger" disabled={busy} onclick={() => void handleDisableReflector()}>
                    Disable
                  </button>
                {/if}
                <button type="submit" class="btn btn-sm btn-primary" disabled={busy}>
                  Save &amp; Test
                </button>
              </div>
            </div>
          </form>
        {/if}
      </Card>
    {/if}
  </Section>

  <MemoryDecayCard {decayConfig} onUpdated={onRefresh} />
</div>
