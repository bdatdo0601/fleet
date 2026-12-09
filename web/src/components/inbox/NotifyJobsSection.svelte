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

<Section title={`Notification Jobs (${activeJobs.length})`} className="inbox-section">
  <div class="notify-job-banner card">
    <div class="notify-job-banner-text">
      <strong>Sacred Notifications (Opt-in by default)</strong>
      <div class="small muted">
        Jev evaluates inbound events and scheduled checks against these requests. Jobs auto-retire on time limits or when work completes.
      </div>
    </div>
    <button type="button" class="btn btn-sm btn-primary" onclick={openCreateModal}>
      + Add Notify Job
    </button>
  </div>

  {#if activeJobs.length === 0}
    <div class="card empty-state">
      No active notification jobs. Ask your assistant in chat or click + Add Notify Job.
    </div>
  {:else}
    <div class="inbox-list">
      {#each activeJobs as job (job.id)}
        {@const rLabel = routingLabel(job)}
        {@const isAutoTopic = String(job.topic_id || "").toLowerCase() === "auto"}
        {@const sources = Array.isArray(job.sources) ? job.sources : []}
        {@const meta = jobMetaParts(job)}
        <article class="card inbox-card">
          <div class="inbox-card-top">
            <div class="inbox-card-title-row">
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
            <span class="inbox-meta">{formatNotifyJobLifetime(job)}</span>
          </div>

          {#if job.description}
            <div class="inbox-excerpt">{job.description}</div>
          {/if}
          <div class="inbox-meta">{meta.join(" · ")}</div>
          <div class="inbox-actions">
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
    <details class="details-box mt-2">
      <summary>Recently Auto-Retired ({retiredJobs.length})</summary>
      <div class="inbox-list mt-2">
        {#each retiredJobs as job (job.id)}
          <article class="card inbox-card">
            <div class="inbox-card-top">
              <div class="inbox-card-title-row">
                <Badge text={job.status === "completed" ? "Completed" : "Expired"} variant="neutral" />
                <strong>{job.title}</strong>
              </div>
              <span class="inbox-meta">{relTime(job.updated_at)}</span>
            </div>
            {#if job.status_reason}
              <div class="inbox-excerpt">{job.status_reason}</div>
            {/if}
            <div class="inbox-actions">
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
