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

  function formatNextDue(iso?: string) {
    if (!iso) {
      return "";
    }

    const ms = Date.parse(iso);

    if (!Number.isFinite(ms)) {
      return "";
    }

    const secs = Math.ceil((ms - Date.now()) / 1000);

    if (secs <= 0) {
      return "due now";
    }

    if (secs < 60) {
      return `next due in ${secs}s`;
    }

    if (secs < 3600) {
      return `next due in ${Math.ceil(secs / 60)}m`;
    }

    return `next due in ${Math.ceil(secs / 3600)}h`;
  }

  const lastRunSummary = $derived.by(() => {
    if (!status) {
      return loading ? "Loading triage status…" : "Triage status unavailable";
    }

    const head = status.last_run_at ? `Last sweep ${relTime(status.last_run_at)}` : "No sweep run yet";

    const metrics: [number | undefined, string][] = [
      [status.reviewed_count, "reviewed"],
      [status.direct_notified_count, "briefed"],
      [status.investigated_count, "investigated"],
      [status.open_count, "open"],
      [status.ready_count, "ready"],
      [status.settling_count, "settling"],
      [status.deferred_count, "deferred"],
      [status.stale_conflicts_count, "cas conflicts"],
      [status.dead_events_count, "dead events"],
    ];

    const parts = [head];

    for (const [val, label] of metrics) {
      if ((val || 0) > 0) {
        parts.push(`${val} ${label}`);
      }
    }

    const pending = status.pending_digests_count ?? status.pending_events_count ?? 0;

    if (pending > 0) {
      const cap = status.max_pending_digests || 0;
      parts.push(cap > 0 ? `${pending}/${cap} pending digests` : `${pending} pending digests`);
    }

    const nextDueLabel = formatNextDue(status.next_due_at);

    if (nextDueLabel) {
      parts.push(nextDueLabel);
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
          text={status.enabled ? "EDF Debounce" : "Paused"}
          variant={status.enabled ? "ok" : "neutral"}
        />
        {#if status.quiet_hours_active}
          <Badge text="Quiet Hours" variant="warn" />
        {/if}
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
