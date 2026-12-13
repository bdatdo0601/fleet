<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import { formatFutureRelTime } from "../../lib/chat/schedules";
  import { parseTimestampMs } from "../../lib/inboxStream";
  import { formatNotifyJobLifetime, formatNotifyJobMode } from "../../lib/notifyJobs";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { NotifyJob } from "../../lib/types";
  import { INPUT_CLS, SELECT_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import CreateNotifyJobModal from "./CreateNotifyJobModal.svelte";

  interface Props {
    activeJobs?: NotifyJob[];
    retiredJobs?: NotifyJob[];
    onChanged?: () => void | Promise<void>;
  }

  let { activeJobs = [], retiredJobs = [], onChanged }: Props = $props();

  type JobStatusFilter = "active" | "retired" | "all";

  type JobSortKey = "newest" | "title";

  let statusFilter = $state<JobStatusFilter>("active");
  let sortKey = $state<JobSortKey>("newest");
  let searchQuery = $state("");
  let bulkCollapsed = $state<boolean | null>(null);
  let collapseOverrides = $state<Record<string, boolean>>({});
  let busyIds = $state<Record<string, boolean>>({});

  const ROUTING_LABELS = new Map<string, string>([
    ["wake", "Wake"],
    ["attach_context", "Context"],
    ["resolve", "Resolve"],
    ["ignore", "Ignore"],
  ]);

  function parseJobStatusFilter(raw: string) {
    if (raw === "retired" || raw === "all") {
      return raw;
    }

    return "active" satisfies JobStatusFilter;
  }

  function parseJobSortKey(raw: string) {
    return raw === "title" ? ("title" satisfies JobSortKey) : ("newest" satisfies JobSortKey);
  }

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

  const visibleEntries = $derived.by(() => {
    const combined = [
      ...(statusFilter === "retired" ? [] : activeJobs.map((job) => ({ job, retired: false }))),
      ...(statusFilter === "active" ? [] : retiredJobs.map((job) => ({ job, retired: true }))),
    ];

    const needle = searchQuery.trim().toLowerCase();

    const filtered = needle
      ? combined.filter(({ job }) =>
          [job.title, job.description, job.channel_id, job.match_query, ...(job.sources || [])]
            .filter(Boolean)
            .join(" ")
            .toLowerCase()
            .includes(needle)
        )
      : combined;

    return [...filtered].sort((a, b) => {
      if (sortKey === "title") {
        return a.job.title.localeCompare(b.job.title);
      }

      if (a.retired !== b.retired) {
        return a.retired ? 1 : -1;
      }

      return parseTimestampMs(b.job.updated_at) - parseTimestampMs(a.job.updated_at);
    });
  });

  function isExpanded(id: string, retired: boolean) {
    if (Object.hasOwn(collapseOverrides, id)) {
      return collapseOverrides[id];
    }

    if (bulkCollapsed !== null) {
      return !bulkCollapsed;
    }

    return !retired;
  }

  const anyVisibleExpanded = $derived(
    visibleEntries.some((entry) => isExpanded(entry.job.id, entry.retired))
  );

  function toggleAllCollapsed() {
    bulkCollapsed = anyVisibleExpanded;
    collapseOverrides = {};
  }

  function toggleCard(id: string, retired: boolean) {
    const nextVal = !isExpanded(id, retired);
    collapseOverrides = { ...collapseOverrides, [id]: nextVal };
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

<div class="flex flex-wrap items-center gap-2 mb-3">
  <input
    type="search"
    aria-label="Search notify jobs"
    placeholder="Filter notify jobs…"
    class={`${INPUT_CLS} flex-[1_1_170px] py-[5px] text-xs`}
    bind:value={searchQuery}
  />

  <select
    aria-label="Filter notify jobs"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={statusFilter}
    onchange={(e) => {
      statusFilter = parseJobStatusFilter(e.currentTarget.value);
    }}
  >
    <option value="active">Active ({activeJobs.length})</option>
    <option value="retired">Retired ({retiredJobs.length})</option>
    <option value="all">All ({activeJobs.length + retiredJobs.length})</option>
  </select>

  <select
    aria-label="Sort notify jobs"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={sortKey}
    onchange={(e) => {
      sortKey = parseJobSortKey(e.currentTarget.value);
    }}
  >
    <option value="newest">Sort: Newest</option>
    <option value="title">Sort: Title</option>
  </select>

  <button
    type="button"
    class="btn btn-sm"
    disabled={visibleEntries.length === 0}
    onclick={toggleAllCollapsed}
  >
    {anyVisibleExpanded ? "Collapse all" : "Expand all"}
  </button>

  <button type="button" class="btn btn-sm btn-primary" onclick={openCreateModal}>
    + Add Notify Job
  </button>
</div>

{#if visibleEntries.length === 0}
  <EmptyState>
    {#if searchQuery.trim()}
      No notification jobs match "{searchQuery.trim()}".
    {:else if statusFilter === "retired"}
      No recently retired notification jobs.
    {:else}
      No active notification jobs. Ask your assistant in chat or click + Add Notify Job.
    {/if}
  </EmptyState>
{:else}
  <div class="flex flex-col gap-2.5">
    {#each visibleEntries as entry (entry.job.id)}
      {@const job = entry.job}
      {@const expanded = isExpanded(job.id, entry.retired)}
      {@const rLabel = routingLabel(job)}
      {@const isAutoTopic = String(job.topic_id || "").toLowerCase() === "auto"}
      {@const sources = Array.isArray(job.sources) ? job.sources : []}
      {@const meta = jobMetaParts(job)}
      <article
        class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0"
      >
        <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
          <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
            {#if entry.retired}
              <Badge text={job.status === "completed" ? "Completed" : "Expired"} variant="neutral" />
            {:else}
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
            {/if}
            <button
              type="button"
              class="flex items-center gap-1.5 min-w-0 text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
              aria-expanded={expanded}
              onclick={() => toggleCard(job.id, entry.retired)}
            >
              <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
              <span class={expanded ? "break-words" : "truncate"}>{job.title}</span>
            </button>
          </div>
          <span class="text-xs text-text-soft shrink-0">
            {entry.retired ? relTime(job.updated_at) : formatNotifyJobLifetime(job)}
          </span>
        </div>

        {#if expanded}
          {#if entry.retired}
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
          {:else}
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
          {/if}
        {:else if entry.retired && job.status_reason}
          <div class="text-xs text-text-soft truncate">{job.status_reason}</div>
        {:else if !entry.retired && job.description}
          <div class="text-xs text-text-soft truncate">{job.description}</div>
        {/if}
      </article>
    {/each}
  </div>
{/if}
