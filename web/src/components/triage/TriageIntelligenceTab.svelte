<script lang="ts">
  import { onMount } from "svelte";
  import { relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    fetchTriageIntelligence,
    type SourceSignalStats,
    type StreamProfile,
    saveTriagePolicyMarkdown,
    type TriageIntelligenceOverview,
    triggerTriagePolicyDistill,
  } from "../../lib/triageIntelligenceApi";
  import { suggestMatchExprFromSubject } from "../../lib/triageRulesApi";
  import type { BadgeVariant } from "../../lib/types";
  import {
    SELECT_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    TEXTAREA_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import CreateTriageRuleModal from "./CreateTriageRuleModal.svelte";

  interface Props {
    refreshNonce?: number;
    onNavigate?: (hash: string) => void;
    onChanged?: () => void;
  }

  let { refreshNonce = 0, onNavigate, onChanged }: Props = $props();

  let windowDays = $state(30);
  let loading = $state(true);
  let distilling = $state(false);
  let savingPolicy = $state(false);
  let loadError = $state("");
  let overview = $state<TriageIntelligenceOverview | null>(null);
  let policyMarkdown = $state("");
  let initialized = false;

  function archetypeLabel(arch: string) {
    switch (arch.trim().toLowerCase()) {
      case "rolling_digest":
        return "Rolling digest";
      case "ephemeral_alert":
        return "Ephemeral";
      default:
        return "Work item";
    }
  }

  function archetypeVariant(arch: string) {
    switch (arch.trim().toLowerCase()) {
      case "rolling_digest":
        return "info" satisfies BadgeVariant;
      case "ephemeral_alert":
        return "warn" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function signalLabelText(label: string) {
    switch (label.trim().toLowerCase()) {
      case "high_signal":
        return "High signal";
      case "low_signal":
        return "Low signal";
      case "filtered_only":
        return "Filtered only";
      default:
        return label || "Neutral";
    }
  }

  function signalVariant(label: string) {
    switch (label.trim().toLowerCase()) {
      case "high_signal":
        return "ok" satisfies BadgeVariant;
      case "low_signal":
        return "warn" satisfies BadgeVariant;
      case "filtered_only":
        return "neutral" satisfies BadgeVariant;
      default:
        return "info" satisfies BadgeVariant;
    }
  }

  function formatPrefixes(prof: StreamProfile) {
    const items = [...(prof.match_type_prefixes ?? []), ...(prof.match_subj_prefixes ?? [])];

    return items.slice(0, 4).join(", ") || "category match";
  }

  async function loadAll() {
    loadError = "";

    try {
      const res = await fetchTriageIntelligence(windowDays);

      overview = res;
      policyMarkdown = res.policy?.markdown ?? "";
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  async function handleDistillNow() {
    if (distilling) {
      return;
    }

    distilling = true;

    try {
      const res = await triggerTriagePolicyDistill();

      if (overview) {
        overview = { ...overview, policy: res.policy };
      }

      policyMarkdown = res.policy.markdown;
      appStore.toast("Editorial triage policy distilled", "ok");
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      distilling = false;
    }
  }

  async function handleSavePolicy() {
    if (savingPolicy) {
      return;
    }

    savingPolicy = true;

    try {
      const res = await saveTriagePolicyMarkdown(policyMarkdown);

      if (overview) {
        overview = { ...overview, policy: res.policy };
      }

      policyMarkdown = res.policy.markdown;
      appStore.toast("Saved TRIAGE_POLICY.md", "ok");
      onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      savingPolicy = false;
    }
  }

  function openRouteRuleModal(sig: SourceSignalStats) {
    const matchExpr = suggestMatchExprFromSubject({
      category: sig.category,
      traceKey: sig.sample_trace_key,
    });

    appStore.openModal(
      "Create Routing Rule from Source Signal",
      CreateTriageRuleModal,
      {
        initialName: `Route ${sig.source_key}`,
        initialMatchExpr: matchExpr,
        initialAction: "pass_to_llm",
        initialReason: `Routing rule for ${sig.source_key} (${sig.surfaced} surfaced, ${sig.opened + sig.investigated} opened)`,
        category: sig.category,
        traceKey: sig.sample_trace_key,
        onNavigate,
        onSaved: () => {
          void loadAll();
          onChanged?.();
        },
      },
    );
  }

  onMount(() => {
    initialized = true;
    void loadAll();
  });

  $effect(() => {
    const _w = windowDays;
    const _n = refreshNonce;

    if (initialized) {
      void _w;
      void _n;
      void loadAll();
    }
  });
</script>

<div class="flex flex-col gap-3.5 min-w-0">
  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2 text-xs text-text-muted">
      <Badge
        text={overview?.structured_output === false ? "JSON Fallback Mode" : "JSON Schema Output"}
        variant={overview?.structured_output === false ? "warn" : "info"}
      />
      <Badge
        text={overview?.distill_enabled === false ? "Auto-Distill Off" : "Auto-Distill On"}
        variant={overview?.distill_enabled === false ? "neutral" : "ok"}
      />
    </div>

    <div class="flex items-center gap-1.5">
      <select class={SELECT_CLS} bind:value={windowDays} aria-label="Precision window days">
        <option value={7}>Last 7 days</option>
        <option value={30}>Last 30 days</option>
        <option value={90}>Last 90 days</option>
      </select>
      <button type="button" class="btn btn-sm" onclick={() => void loadAll()}>
        Refresh
      </button>
    </div>
  </div>

  {#if loading}
    <EmptyState title="Loading stream intelligence…" />
  {:else if overview}
    <Card className="flex flex-col gap-2.5 min-w-0">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div>
          <strong class="text-sm">Registered Stream Profiles ({overview.stream_profiles.length})</strong>
          <p class="m-0 text-xs text-text-muted">
            Canonical archetypes drive rolling consolidation, TTL defaults, and semantic Jev bypass rules across built-in and plugin sources.
          </p>
        </div>
      </div>

      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Stream</th>
              <th class={TABLE_TH_CLS}>Archetype</th>
              <th class={TABLE_TH_CLS}>Rolling Key &amp; TTL</th>
              <th class={TABLE_TH_CLS}>Match Prefixes</th>
              <th class={TABLE_TH_CLS}>Source</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each overview.stream_profiles as prof (prof.category)}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS} data-label="Stream">
                  <div class="flex flex-col gap-0.5">
                    <span class="font-medium text-text">{prof.label || prof.category}</span>
                    <span class="font-mono text-[11px] text-text-soft">{prof.category} · badge: {prof.track_badge || prof.track_kind}</span>
                  </div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Archetype">
                  <div class="flex flex-wrap items-center gap-1">
                    <Badge text={archetypeLabel(prof.archetype)} variant={archetypeVariant(prof.archetype)} />
                    {#if prof.skip_jev_correlation}
                      <Badge text="Skip Jev" variant="neutral" title="Skips semantic Jev correlation on rolling streams" />
                    {/if}
                  </div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Rolling Key & TTL">
                  <div class="flex flex-col gap-0.5 font-mono text-[11px] text-text-muted">
                    <span>{prof.rolling_key_template || "—"}</span>
                    <span class="text-text-soft">FYI TTL {prof.fyi_ttl_hours ?? 24}h</span>
                  </div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Match Prefixes">
                  <span class="font-mono text-[11px] text-text-soft">{formatPrefixes(prof)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Source">
                  <Badge text={prof.source || "builtin"} variant="neutral" />
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </Card>

    <Card className="flex flex-col gap-2.5 min-w-0">
      <div>
        <strong class="text-sm">Source Signal Precision ({overview.window_days}d)</strong>
        <p class="m-0 text-xs text-text-muted">
          Surfaced volume versus thread opens, investigations, snoozes, and ranking feedback injected into Stage 2 prompt evaluation. Marking items done is tracked as a neutral read acknowledgment, not a negative signal.
        </p>
      </div>

      {#if overview.source_signals.length === 0}
        <EmptyState
          title="No source precision history yet."
          description="Source metrics populate as packets are triaged, surfaced to Briefings, or acted on."
        />
      {:else}
        <div class={TABLE_WRAP_CLS}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr>
                <th class={TABLE_TH_CLS}>Source</th>
                <th class={TABLE_TH_CLS}>Signal</th>
                <th class={TABLE_TH_CLS}>Surfaced / Digest-only</th>
                <th class={TABLE_TH_CLS}>Opened + Investigated</th>
                <th class={TABLE_TH_CLS}>Feedback</th>
                <th class={TABLE_TH_CLS}>Action</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each overview.source_signals as sig (sig.source_key)}
                {@const engPct = Math.round((sig.engagement_rate || 0) * 100)}
                <tr class={TABLE_TR_CLS}>
                  <td class={TABLE_TD_CLS} data-label="Source">
                    <div class="flex flex-col gap-0.5">
                      <span class="font-mono text-xs text-text">{sig.source_key}</span>
                      {#if sig.category}
                        <span class="text-[11px] text-text-soft">{sig.category}</span>
                      {/if}
                    </div>
                  </td>
                  <td class={TABLE_TD_CLS} data-label="Signal">
                    <Badge text={signalLabelText(sig.signal_label)} variant={signalVariant(sig.signal_label)} />
                  </td>
                  <td class={TABLE_TD_CLS} data-label="Surfaced">
                    <span class="font-mono text-xs tabular-nums">
                      {sig.surfaced} surfaced · {sig.digests_withheld ?? sig.digests_dropped} digest-only
                    </span>
                  </td>
                  <td class={TABLE_TD_CLS} data-label="Engagement">
                    <span class="font-mono text-xs tabular-nums">
                      {sig.opened + sig.investigated} ({engPct}%)
                    </span>
                  </td>
                  <td class={TABLE_TD_CLS} data-label="Feedback">
                    <span class="font-mono text-[11px] text-text-muted tabular-nums">
                      {sig.done} done · {sig.ranked_lower ?? sig.user_noise ?? 0} lower · {sig.ranked_higher ?? 0} higher · {sig.snoozed} snooze
                    </span>
                  </td>
                  <td class={TABLE_TD_CLS} data-label="Action">
                    <button
                      type="button"
                      class="btn btn-sm"
                      onclick={() => openRouteRuleModal(sig)}
                    >
                      + Route Rule
                    </button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </Card>

    <Card className="flex flex-col gap-2.5 min-w-0">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-col gap-0.5">
          <div class="flex flex-wrap items-center gap-1.5">
            <strong class="text-sm">Distilled Editorial Policy ({overview.policy.path})</strong>
            <Badge
              text={overview.policy.needs_distill ? "Needs Distill" : "Up to Date"}
              variant={overview.policy.needs_distill ? "warn" : "ok"}
            />
            <span class="text-[11px] font-mono text-text-soft">
              Feedback: {overview.policy.feedback_count}
              {#if overview.policy.last_distilled_at}
                · Distilled {relTime(overview.policy.last_distilled_at)}
              {/if}
            </span>
          </div>
          <p class="m-0 text-xs text-text-muted">
            Primary editorial policy injected into Stage 2 user context. Rules under <code>## Always Follow</code> stay pinned across auto-distillation while <code>## Learned from Feedback</code> updates automatically.
          </p>
        </div>

        <button
          type="button"
          class="btn btn-sm"
          disabled={distilling}
          onclick={() => void handleDistillNow()}
        >
          {distilling ? "Distilling…" : "Distill Now"}
        </button>
      </div>

      {#if overview.policy.last_error}
        <AlertBanner variant="warn">Last distillation error: {overview.policy.last_error}</AlertBanner>
      {/if}

      <textarea
        class={`${TEXTAREA_CLS} min-h-[160px] font-mono text-xs`}
        bind:value={policyMarkdown}
        aria-label="Editorial triage policy markdown"
      ></textarea>

      <div class="flex justify-end">
        <button
          type="button"
          class="btn btn-primary btn-sm"
          disabled={savingPolicy}
          onclick={() => void handleSavePolicy()}
        >
          {savingPolicy ? "Saving…" : "Save Policy"}
        </button>
      </div>
    </Card>
  {/if}
</div>
