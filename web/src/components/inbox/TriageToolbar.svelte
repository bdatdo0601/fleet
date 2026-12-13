<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { TriageStatus } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";

  interface Props {
    onRefresh: () => Promise<void>;
    onNavigate?: (hash: string) => void;
    onConfigure?: () => void;
    showConfigure?: boolean;
  }

  let { onRefresh, onNavigate, onConfigure, showConfigure = true }: Props = $props();

  let status = $state<TriageStatus | null>(null);
  let loading = $state(false);
  let running = $state(false);
  let statusError = $state("");

  async function loadStatus() {
    loading = true;
    statusError = "";

    try {
      status = await api<TriageStatus>("GET", "/v1/assistant/triage/status");
    } catch (err) {
      statusError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  async function runTriageNow() {
    if (running) {
      return;
    }

    running = true;

    try {
      const res = await api<{ ok?: boolean; status?: TriageStatus }>(
        "POST",
        "/v1/assistant/triage/run",
        { mode: "sweep" },
      );

      if (res?.status) {
        status = res.status;
      }

      appStore.toast("Triage sweep completed", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      running = false;
    }
  }

  function openTriageSettings() {
    if (onConfigure) {
      onConfigure();

      return;
    }

    if (onNavigate) {
      onNavigate("#inbox/triage");

      return;
    }

    appStore.navigate("#inbox/triage");
  }

  $effect(() => {
    untrack(() => {
      void loadStatus();
    });
  });

  const lastRunSummary = $derived.by(() => {
    if (!status) {
      return loading ? "Loading triage status…" : "Triage status unavailable";
    }

    const parts: string[] = [];

    if (status.last_run_at) {
      parts.push(`Last sweep ${relTime(status.last_run_at)}`);
    } else {
      parts.push("No sweep run yet");
    }

    if ((status.reviewed_count || 0) > 0) {
      parts.push(`${status.reviewed_count} reviewed`);
    }

    if ((status.direct_notified_count || 0) > 0) {
      parts.push(`${status.direct_notified_count} briefed`);
    }

    if ((status.investigated_count || 0) > 0) {
      parts.push(`${status.investigated_count} investigated`);
    }

    if ((status.held_count || 0) > 0) {
      parts.push(`${status.held_count} held`);
    }

    if ((status.pending_unread_count || 0) > 0) {
      parts.push(`${status.pending_unread_count} pending`);
    }

    return parts.join(" · ");
  });
</script>

<div
  class="mb-3 px-3.5 py-2.5 rounded-[12px] border border-border-subtle bg-surface shadow-card flex flex-wrap items-center justify-between gap-2.5 min-w-0"
>
  <div class="flex flex-col gap-0.5 min-w-0">
    <div class="flex flex-wrap items-center gap-2">
      <strong class="text-[13px] text-text">Triage</strong>
      {#if status}
        <Badge
          text={status.enabled ? `Every ${status.interval_minutes}m` : "Paused"}
          variant={status.enabled ? "ok" : "neutral"}
        />
      {/if}
    </div>
    <div class="text-xs text-text-soft">
      {#if statusError}
        <span class="text-danger">{statusError}</span>
      {:else}
        {lastRunSummary}
      {/if}
    </div>
    {#if status?.last_error}
      <div class="text-xs text-danger">Last error: {status.last_error}</div>
    {/if}
  </div>
  <div class="flex flex-wrap items-center gap-1.5">
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={running}
      onclick={() => void runTriageNow()}
    >
      {running ? "Running…" : "Run Triage now"}
    </button>
    {#if showConfigure}
      <button type="button" class="btn btn-sm" onclick={openTriageSettings}>
        Configure
      </button>
    {/if}
  </div>
</div>
