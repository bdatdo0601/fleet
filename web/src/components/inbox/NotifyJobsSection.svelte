<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import { formatFutureRelTime } from "../../lib/chat/schedules";
  import { formatNotifyJobLifetime, formatNotifyJobMode } from "../../lib/notifyJobs";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { NotifyJob } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import CreateNotifyJobModal from "./CreateNotifyJobModal.svelte";

  interface Props {
    activeJobs?: NotifyJob[];
    retiredJobs?: NotifyJob[];
    onChanged?: () => void | Promise<void>;
  }

  let { activeJobs = [], retiredJobs = [], onChanged }: Props = $props();

  let busyIds = $state<Record<string, boolean>>({});

  const ROUTING_LABELS = new Map<string, string>([
    ["wake", "Wake"],
    ["attach_context", "Context"],
    ["resolve", "Resolve"],
    ["ignore", "Ignore"],
  ]);

  function setBusy(id: string, on: boolean) {
    const next = { ...busyIds };

    if (on) {
      next[id] = true;
    } else {
      delete next[id];
    }

    busyIds = next;
  }

  function routingLabel(job: NotifyJob) {
    const act = String(job.routing_action || "notify").toLowerCase();

    return ROUTING_LABELS.get(act) || "";
  }

  function jobMetaParts(job: NotifyJob) {
    return [
      `#${job.channel_id || "general"}`,
      `Triggered ${job.trigger_count || 0}x`,
      Number(job.debounce_seconds || 0) > 0 ? `Debounce ${job.debounce_seconds}s` : "",
      job.match_query ? `Query: ${job.match_query}` : "",
      job.last_matched_at ? `Last ping ${relTime(job.last_matched_at)}` : "",
      job.next_check_at ? `Next check ${formatFutureRelTime(job.next_check_at)}` : "",
    ].filter(Boolean);
  }

  async function removeJob(job: NotifyJob) {
    if (busyIds[job.id]) {
      return;
    }

    setBusy(job.id, true);

    try {
      await api("DELETE", `/v1/assistant/notify-jobs/${encodeURIComponent(job.id)}`);
      appStore.toast(`Removed "${job.title}"`, "ok");

      if (onChanged) {
        await onChanged();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove notify job", "error");
    } finally {
      setBusy(job.id, false);
    }
  }

  async function dismissRetiredJob(job: NotifyJob) {
    if (busyIds[job.id]) {
      return;
    }

    setBusy(job.id, true);

    try {
      await api("DELETE", `/v1/assistant/notify-jobs/${encodeURIComponent(job.id)}`);

      if (onChanged) {
        await onChanged();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to dismiss retired job", "error");
    } finally {
      setBusy(job.id, false);
    }
  }

  function openCreateModal() {
    appStore.openModal("Add Notification Job", CreateNotifyJobModal, {
      onCreated: onChanged,
    });
  }
</script>

<Section title={`Notification Jobs (${activeJobs.length})`} className="mb-[18px]">
  <div
    class="flex flex-wrap items-center justify-between gap-2.5 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card mb-2.5 max-md:p-3"
  >
    <div class="flex flex-col gap-[3px] min-w-0 flex-[1_1_240px]">
      <strong>Sacred Notifications (Opt-in by default)</strong>
      <div class="text-xs text-text-soft">
        Jev evaluates inbound events and scheduled checks against these requests. Jobs auto-retire on time limits or when work completes.
      </div>
    </div>
    <button type="button" class="btn btn-sm btn-primary" onclick={openCreateModal}>
      + Add Notify Job
    </button>
  </div>

  {#if activeJobs.length === 0}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      No active notification jobs. Ask your assistant in chat or click + Add Notify Job.
    </div>
  {:else}
    <div class="flex flex-col gap-2.5">
      {#each activeJobs as job (job.id)}
        {@const rLabel = routingLabel(job)}
        {@const isAutoTopic = String(job.topic_id || "").toLowerCase() === "auto"}
        {@const sources = Array.isArray(job.sources) ? job.sources : []}
        {@const meta = jobMetaParts(job)}
        <article
          class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0"
        >
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge text={formatNotifyJobMode(job)} variant="info" />
              {#if rLabel}
                <Badge text={rLabel} variant="neutral" />
              {/if}
              {#if job.evaluator}
                <Badge text={job.evaluator} variant="neutral" />
              {/if}
              {#if job.auto_complete}
                <Badge text="Auto-complete" variant="info" />
              {/if}
              {#if isAutoTopic}
                <Badge text="Auto-topic" variant="neutral" />
              {/if}
              {#if job.priority === "urgent"}
                <Badge text="Urgent" variant="danger" />
              {/if}
              {#each sources as s (s)}
                <Badge text={s} variant="neutral" />
              {/each}
              <strong>{job.title}</strong>
            </div>
            <span class="text-xs text-text-soft">{formatNotifyJobLifetime(job)}</span>
          </div>

          {#if job.description}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {job.description}
            </div>
          {/if}
          <div class="text-xs text-text-soft">{meta.join(" · ")}</div>
          <div class="flex flex-wrap gap-2 mt-0.5">
            <button
              type="button"
              class="btn btn-sm btn-danger"
              disabled={Boolean(busyIds[job.id])}
              onclick={() => void removeJob(job)}
            >
              Remove
            </button>
          </div>
        </article>
      {/each}
    </div>
  {/if}

  {#if retiredJobs.length > 0}
    <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 mt-2">
      <summary class="cursor-pointer font-semibold text-[13px] text-text">
        Recently Auto-Retired ({retiredJobs.length})
      </summary>
      <div class="flex flex-col gap-2.5 mt-2">
        {#each retiredJobs as job (job.id)}
          <article
            class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0"
          >
            <div class="flex flex-wrap items-baseline justify-between gap-2">
              <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
                <Badge text={job.status === "completed" ? "Completed" : "Expired"} variant="neutral" />
                <strong>{job.title}</strong>
              </div>
              <span class="text-xs text-text-soft">{relTime(job.updated_at)}</span>
            </div>
            {#if job.status_reason}
              <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
                {job.status_reason}
              </div>
            {/if}
            <div class="flex flex-wrap gap-2 mt-0.5">
              <button
                type="button"
                class="btn btn-sm"
                disabled={Boolean(busyIds[job.id])}
                onclick={() => void dismissRetiredJob(job)}
              >
                Dismiss
              </button>
            </div>
          </article>
        {/each}
      </div>
    </details>
  {/if}
</Section>
