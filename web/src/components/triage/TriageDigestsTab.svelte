<script lang="ts">
  import { onMount } from "svelte";
  import { api, relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    fetchDigestPacketDetail,
    fetchDigestPackets,
    forceTriageDigest,
    promoteDigestToBriefing,
    suggestMatchExprFromSubject,
  } from "../../lib/triageRulesApi";
  import type { DigestPacket, DigestPacketsPageResponse } from "../../lib/triageTypes";
  import type { ApprovalRecord, BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import ItemTracePanel from "../chat/ItemTracePanel.svelte";
  import ApprovalProvenanceBox from "../inbox/ApprovalProvenanceBox.svelte";
  import DigestRawEventsPanel from "../inbox/DigestRawEventsPanel.svelte";
  import InboxQueueSection from "../inbox/InboxQueueSection.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import CreateTriageRuleModal from "./CreateTriageRuleModal.svelte";

  interface Props {
    selectedDigestId?: string;
    refreshNonce?: number;
    onNavigate?: (hash: string) => void;
    onChanged?: () => void;
  }

  let { selectedDigestId = "", refreshNonce = 0, onNavigate, onChanged }: Props = $props();

  type DigestFilter = "all" | "collecting" | "enriching" | "deferred" | "triaged" | "digest_only";

  let filter = $state<DigestFilter>("all");
  let page = $state<DigestPacketsPageResponse | null>(null);
  let approvals = $state<ApprovalRecord[]>([]);
  let loading = $state(true);
  let loadError = $state("");
  let expandedId = $state("");
  let traceOpenId = $state("");
  let detailCache = $state<Record<string, DigestPacket>>({});
  let busyId = $state("");
  let showWorkers = $state(false);
  let initialized = false;

  const packets = $derived(page?.items ?? []);

  const filterItems = $derived([
    { id: "all" as const, label: "All", count: null },
    { id: "collecting" as const, label: "Collecting", count: page?.collecting_count ?? null },
    { id: "enriching" as const, label: "Enriching", count: page?.enriching_count ?? null },
    { id: "deferred" as const, label: "Deferred", count: page?.deferred_count ?? null },
    { id: "triaged" as const, label: "Triaged", count: page?.triaged_count ?? null },
    { id: "digest_only" as const, label: "Digest-only", count: page?.digest_only_count ?? null },
  ]);

  function packetBadgeVariant(pkt: DigestPacket) {
    if (pkt.triage_outcome === "escalated" || pkt.severity === "critical" || pkt.severity === "error") {
      return "danger" satisfies BadgeVariant;
    }

    if (pkt.packet_state === "deferred" || pkt.packet_state === "collecting") {
      return "warn" satisfies BadgeVariant;
    }

    if (pkt.triage_outcome === "digest_only" || pkt.triage_outcome === "noise") {
      return "neutral" satisfies BadgeVariant;
    }

    return "ok" satisfies BadgeVariant;
  }

  async function loadAll() {
    loadError = "";

    try {
      const opts =
        filter === "digest_only"
          ? { outcome: "digest_only", limit: 40 }
          : { packet_state: filter === "all" ? "" : filter, limit: 40 };

      const [digRes, aprRes] = await Promise.all([
        fetchDigestPackets(opts),
        api<{ approvals?: ApprovalRecord[] }>("GET", "/v1/assistant/approvals?status=pending"),
      ]);

      page = digRes;
      approvals = Array.isArray(aprRes?.approvals) ? aprRes.approvals : [];

      if (selectedDigestId && !expandedId) {
        expandedId = selectedDigestId;
        await ensureDetail(selectedDigestId);
      }
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  async function ensureDetail(id: string) {
    if (!id || detailCache[id]) {
      return;
    }

    try {
      const res = await fetchDigestPacketDetail(id);

      if (res?.digest) {
        detailCache = { ...detailCache, [id]: res.digest };
      }
    } catch {
      detailCache = { ...detailCache };
    }
  }

  async function toggleExpand(id: string) {
    expandedId = expandedId === id ? "" : id;

    if (expandedId === id) {
      await ensureDetail(id);
    }
  }

  async function triggerSingleTriage(id: string) {
    busyId = id;

    try {
      const res = await forceTriageDigest(id);

      if (res?.digest) {
        detailCache = { ...detailCache, [id]: res.digest };
      }

      appStore.toast("Packet triaged", "ok");
      await loadAll();
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  async function promotePacket(id: string) {
    busyId = id;

    try {
      await promoteDigestToBriefing(id);
      appStore.toast("Promoted to Briefing", "ok");
      await loadAll();
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  function openRuleFromPacket(pkt: DigestPacket) {
    const firstRaw = pkt.raw_events?.[0];
    appStore.openModal(
      "Create Rule from Digest",
      CreateTriageRuleModal,
      {
        initialName: `Rule for ${pkt.subject || pkt.title}`,
        initialMatchExpr: suggestMatchExprFromSubject({
          category: pkt.category,
          subject: pkt.subject,
          traceKey: pkt.trace_key,
          type: firstRaw?.event_type,
          source: firstRaw?.source,
        }),
        category: pkt.category,
        subject: pkt.subject,
        traceKey: pkt.trace_key,
        onSaved: () => {
          void loadAll();
          onChanged?.();
        },
        onNavigate,
      },
      { wide: true },
    );
  }

  async function decideApproval(id: string, decision: "approved" | "denied") {
    busyId = id;

    try {
      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(id)}/decide`, { decision });
      appStore.toast(decision === "approved" ? "Approval granted" : "Approval denied", "ok");
      await loadAll();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  onMount(() => {
    void loadAll().then(() => {
      initialized = true;
    });
  });

  $effect(() => {
    const _f = filter;
    const _n = refreshNonce;

    if (initialized) {
      void _f;
      void _n;
      void loadAll();
    }
  });
</script>

<div class="flex flex-col gap-3.5 min-w-0">
  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  {#if approvals.length > 0}
    <Card className="flex flex-col gap-2">
      <div class="text-xs font-semibold uppercase tracking-[0.04em] text-warn-text">
        Pending Tool Approvals ({approvals.length})
      </div>
      {#each approvals as apr (apr.id)}
        <div class="rounded-[8px] border border-border-subtle bg-surface-alt/50 p-2.5 flex flex-col gap-2 text-xs">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={apr.tool_name || "tool"} variant="warn" />
              <span class="font-medium text-text">{apr.summary || apr.id}</span>
            </div>
            <div class="flex items-center gap-1.5">
              <button type="button" class="btn btn-sm btn-primary" disabled={busyId === apr.id} onclick={() => void decideApproval(apr.id, "approved")}>Approve</button>
              <button type="button" class="btn btn-sm btn-danger" disabled={busyId === apr.id} onclick={() => void decideApproval(apr.id, "denied")}>Deny</button>
            </div>
          </div>
          <ApprovalProvenanceBox approval={apr} onNavigate={onNavigate ?? ((h) => appStore.navigate(h))} />
        </div>
      {/each}
    </Card>
  {/if}

  <div class="flex flex-wrap items-center justify-between gap-2">
    <FilterChips
      items={filterItems}
      active={filter}
      ariaLabel="Filter Digest packets"
      onSelect={(next) => {
        filter = next;
      }}
    />

    <button type="button" class="btn btn-sm" onclick={() => { showWorkers = !showWorkers; }}>
      {showWorkers ? "Hide Worker Pool" : "Worker Pool & Runs"}
    </button>
  </div>

  {#if showWorkers}
    <Card>
      <InboxQueueSection onNavigate={onNavigate ?? ((h) => appStore.navigate(h))} onChanged={() => void loadAll()} />
    </Card>
  {/if}

  {#if loading}
    <EmptyState title="Loading Digest packets…" />
  {:else if packets.length === 0}
    <EmptyState title="No Digest packets in this view." description="Incoming bus events coalesce by trace key into bounded Digest packets until settled or manually triaged." />
  {:else}
    <div class="flex flex-col gap-2 min-w-0">
      {#each packets as pkt (pkt.id)}
        {@const det = detailCache[pkt.id] ?? pkt}
        {@const isExpanded = expandedId === pkt.id}
        <Card padding="compact" className="flex flex-col gap-2 min-w-0">
          <div class="flex flex-wrap items-start justify-between gap-2">
            <button
              type="button"
              class="flex flex-wrap items-center gap-1.5 text-left bg-transparent border-0 p-0 cursor-pointer text-text min-w-0 flex-1"
              onclick={() => void toggleExpand(pkt.id)}
            >
              <span class="text-xs text-text-soft">{isExpanded ? "▾" : "▸"}</span>
              <Badge text={det.packet_state} variant={packetBadgeVariant(det)} />
              {#if det.archetype === "rolling_digest"}
                <Badge text="Rolling digest" variant="info" />
              {:else if det.archetype === "ephemeral_alert"}
                <Badge text="Ephemeral" variant="warn" />
              {/if}
              {#if det.triage_outcome}
                <Badge text={det.triage_outcome} variant="info" />
              {/if}
              <Badge text={`${det.event_count} ev · ${det.settle_tier}`} variant="neutral" />
              {#if !det.trusted}
                <Badge text="untrusted" variant="warn" />
              {/if}
              <strong class="text-[13px] truncate max-w-full">{det.title || det.id}</strong>
            </button>

            <div class="flex flex-wrap items-center gap-1.5 shrink-0">
              <span class="font-mono text-[11px] text-text-soft">{relTime(det.updated_at)}</span>
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={busyId === pkt.id}
                onclick={() => void triggerSingleTriage(pkt.id)}
              >
                {det.packet_state === "triaged" ? "Re-triage" : "Force Triage"}
              </button>
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => {
                  expandedId = pkt.id;
                  traceOpenId = traceOpenId === pkt.id ? "" : pkt.id;
                }}
              >
                {traceOpenId === pkt.id ? "Hide Trace" : "Trace"}
              </button>
              {#if det.triage_outcome === "digest_only" || det.packet_state === "deferred"}
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={busyId === pkt.id}
                  onclick={() => void promotePacket(pkt.id)}
                >
                  Promote
                </button>
              {/if}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => openRuleFromPacket(det)}
              >
                + Rule
              </button>
            </div>
          </div>

          {#if isExpanded}
            <div class="flex flex-col gap-2 pt-1 border-t border-border-subtle text-xs min-w-0">
              <div class="flex flex-wrap gap-3 text-[11px] font-mono text-text-soft">
                <span>id: {det.id}</span>
                <span>cat: {det.category}</span>
                {#if det.archetype}<span>archetype: {det.archetype}</span>{/if}
                {#if det.rolling_key}<span>rolling: {det.rolling_key}</span>{/if}
                {#if det.trace_key}<span>trace: {det.trace_key}</span>{/if}
                {#if det.triage_actor}<span>actor: {det.triage_actor}</span>{/if}
                {#if det.briefing_id}<span>briefing: {det.briefing_id}</span>{/if}
              </div>

              {#if det.source_signal}
                <div class="rounded-[6px] border border-border-subtle bg-surface-alt/50 px-2.5 py-1.5 text-[11px] text-text-muted">
                  <strong class="text-text">Source signal ({det.source_signal.signal_label}):</strong>
                  {det.source_signal.surfaced} surfaced · {Math.round((det.source_signal.engagement_rate || 0) * 100)}% opened · {det.source_signal.digests_dropped} noise
                </div>
              {/if}

              {#if det.summary}
                <p class="m-0 text-text-muted whitespace-pre-wrap break-words">{det.summary}</p>
              {/if}

              {#if det.packet_summary}
                <div class="rounded-[8px] border border-border-subtle bg-surface-alt/50 px-2.5 py-2 flex flex-col gap-1">
                  <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
                    Compacted Packet Summary ({det.packet_summary.signal_hint || "packet"})
                  </div>
                  <div class="font-medium text-text">{det.packet_summary.headline}</div>
                  {#if det.packet_summary.facts && det.packet_summary.facts.length > 0}
                    <ul class="m-0 pl-4 list-disc text-text-muted">
                      {#each det.packet_summary.facts as f, i (`${i}:${f}`)}
                        <li>{f}</li>
                      {/each}
                    </ul>
                  {/if}
                </div>
              {/if}

              {#if det.triage_reason}
                <div class="rounded-[6px] border border-border-subtle bg-surface-alt/40 px-2.5 py-1.5 text-[11px] text-text-muted">
                  <strong class="text-text">Triage reasoning:</strong> {det.triage_reason}
                </div>
              {/if}

              {#if traceOpenId === pkt.id}
                <div class="rounded-[8px] border border-border-subtle bg-surface-alt/30 p-2.5">
                  <ItemTracePanel targetType="digest" targetId={pkt.id} />
                </div>
              {/if}

              {#if det.raw_events && det.raw_events.length > 0}
                <DigestRawEventsPanel
                  events={det.raw_events}
                  canManageTrust={appStore.isAdmin}
                  onTrustUpdated={() => void loadAll()}
                />
              {/if}
            </div>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</div>
