<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import type { AssistantConfig } from "../../lib/chat/settingsTypes";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { fetchTriagePromptPreview } from "../../lib/triageRulesApi";
  import type {
    BriefingGroupingConfig,
    EventTriageConfig,
    SettleTierConfig,
    TriageSystemPromptPreview,
  } from "../../lib/triageTypes";
  import { INPUT_CLS, SELECT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import TriageGroupingSection from "./TriageGroupingSection.svelte";

  interface Props {
    refreshNonce?: number;
    onSaved?: () => void;
  }

  let { refreshNonce = 0, onSaved }: Props = $props();

  let loading = $state(true);
  let saving = $state(false);
  let loadError = $state("");
  let rawConfig = $state<AssistantConfig | null>(null);
  let promptPreview = $state<TriageSystemPromptPreview | null>(null);
  let showPrompt = $state(false);

  let enabled = $state(true);
  let ingestAudit = $state(false);
  let maxPending = $state(10);
  let compactionMode = $state<"auto" | "always" | "off">("auto");
  let compactMinEvents = $state(3);
  let compactMaxChars = $state(1500);
  let compactionModel = $state("");
  let triageModel = $state("");
  let researchModel = $state("");
  let priorContextDays = $state(7);
  let maxDefers = $state(4);
  let suggestRules = $state(false);
  let structuredOutput = $state(true);
  let distillPolicyEnabled = $state(true);
  let respectQuietHours = $state(true);
  let quietStart = $state("23:00");
  let quietEnd = $state("07:00");
  let timezone = $state("Local");
  let boardMaxItems = $state(15);
  let overflowMode = $state<"collapse_fyi" | "drop_oldest_fyi">("collapse_fyi");
  let scheduledFlushEnabled = $state(true);
  let scheduledFlushTimes = $state("08:30, 17:30");
  let watchBackoff = $state("15, 30, 60, 120");
  let watchMaxChecks = $state(6);
  let digestRetention = $state(30);
  let briefingRetention = $state(30);
  let triageInstructions = $state("");
  let ttlGithub = $state(24);
  let ttlSlack = $state(24);
  let ttlMail = $state(48);
  let ttlAgent = $state(12);
  let ttlRss = $state(24);
  let ttlOther = $state(24);
  let settleTiers = $state<SettleTierConfig[]>([]);
  let grouping = $state<BriefingGroupingConfig>({});
  let initialized = false;

  function normalizeCompactionMode(v?: string) {
    if (v === "always") {
      return "always" as const;
    }

    if (v === "off") {
      return "off" as const;
    }

    return "auto" as const;
  }

  function normalizeOverflowMode(v?: string) {
    return v === "drop_oldest_fyi" ? ("drop_oldest_fyi" as const) : ("collapse_fyi" as const);
  }

  function applyCategoryTTLs(ttls: Record<string, number> | undefined) {
    const map = ttls ?? {};

    ttlGithub = map.github ?? 24;
    ttlSlack = map.slack ?? 24;
    ttlMail = map.mail ?? 48;
    ttlAgent = map.agent ?? 12;
    ttlRss = map.rss ?? 24;
    ttlOther = map.other ?? 24;
  }

  function applyTriageLifecycle(t: EventTriageConfig) {
    boardMaxItems = t.board_max_items ?? 15;
    overflowMode = normalizeOverflowMode(t.overflow_mode);
    scheduledFlushEnabled = t.scheduled_flush_enabled !== false;
    scheduledFlushTimes = Array.isArray(t.scheduled_flush_times) ? t.scheduled_flush_times.join(", ") : "08:30, 17:30";
    watchBackoff = Array.isArray(t.watch_backoff_minutes) ? t.watch_backoff_minutes.join(", ") : "15, 30, 60, 120";
    watchMaxChecks = t.watch_max_checks ?? 6;
    digestRetention = t.digest_retention_days ?? 30;
    briefingRetention = t.briefing_retention_days ?? 30;
    triageInstructions = t.triage_instructions ?? "";
    applyCategoryTTLs(t.fyi_ttl_hours_by_category);
    settleTiers = Array.isArray(t.settle_tiers) ? t.settle_tiers.map((s) => ({ ...s })) : [];
    grouping = t.grouping ? { ...t.grouping } : {};
  }

  function applyConfig(cfg: AssistantConfig) {
    rawConfig = cfg;
    const ev = cfg.events ?? {};
    const t: EventTriageConfig = ev.triage ?? {};
    enabled = t.enabled !== false;
    ingestAudit = t.ingest_audit_events === true;
    maxPending = t.max_pending_packets ?? 10;
    compactionMode = normalizeCompactionMode(t.compaction_mode);
    compactMinEvents = t.compact_min_events ?? 3;
    compactMaxChars = t.compact_max_chars ?? 1500;
    compactionModel = t.compaction_model ?? "";
    triageModel = t.model ?? "";
    researchModel = t.research_model ?? "";
    priorContextDays = t.prior_context_days ?? 7;
    maxDefers = t.max_defers ?? 4;
    suggestRules = t.suggest_rules === true;
    structuredOutput = t.structured_output !== false;
    distillPolicyEnabled = t.distill_policy_enabled !== false;
    respectQuietHours = t.respect_quiet_hours !== false;
    quietStart = ev.quiet_hours_start ?? "23:00";
    quietEnd = ev.quiet_hours_end ?? "07:00";
    timezone = ev.timezone ?? "Local";
    applyTriageLifecycle(t);
  }

  function clampInt(val: number | string, minVal: number, fallback: number) {
    const n = Number(val);

    return Math.max(minVal, Number.isFinite(n) && n > 0 ? n : fallback);
  }

  function buildSettleTiersPatch() {
    return settleTiers.map((t) => ({
      ...t,
      id: t.id.trim(),
      label: t.label.trim(),
      match_expr: t.match_expr.trim(),
      debounce_seconds: Math.max(0, Number(t.debounce_seconds) || 0),
      max_wait_seconds: Math.max(0, Number(t.max_wait_seconds) || 0),
      max_events_per_packet: clampInt(t.max_events_per_packet, 1, 25),
    }));
  }

  function buildTriagePatch() {
    const flushTimes = scheduledFlushTimes
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);

    const backoffs = watchBackoff
      .split(",")
      .map((s) => Number.parseInt(s.trim(), 10))
      .filter((n) => Number.isFinite(n) && n > 0);

    return {
      ...(rawConfig?.events?.triage ?? {}),
      enabled,
      ingest_audit_events: ingestAudit,
      max_pending_packets: clampInt(maxPending, 1, 10),
      settle_tiers: buildSettleTiersPatch(),
      compaction_mode: compactionMode,
      compact_min_events: clampInt(compactMinEvents, 1, 3),
      compact_max_chars: clampInt(compactMaxChars, 200, 1500),
      compaction_model: compactionModel.trim(),
      model: triageModel.trim(),
      research_model: researchModel.trim(),
      prior_context_days: clampInt(priorContextDays, 1, 7),
      max_defers: clampInt(maxDefers, 1, 4),
      suggest_rules: suggestRules,
      structured_output: structuredOutput,
      distill_policy_enabled: distillPolicyEnabled,
      respect_quiet_hours: respectQuietHours,
      fyi_ttl_hours_by_category: {
        github: clampInt(ttlGithub, 1, 24),
        slack: clampInt(ttlSlack, 1, 24),
        mail: clampInt(ttlMail, 1, 48),
        agent: clampInt(ttlAgent, 1, 12),
        rss: clampInt(ttlRss, 1, 24),
        other: clampInt(ttlOther, 1, 24),
      },
      board_max_items: clampInt(boardMaxItems, 1, 15),
      overflow_mode: overflowMode,
      scheduled_flush_enabled: scheduledFlushEnabled,
      scheduled_flush_times: flushTimes,
      watch_backoff_minutes: backoffs.length > 0 ? backoffs : [15, 30, 60, 120],
      watch_max_checks: clampInt(watchMaxChecks, 1, 6),
      digest_retention_days: clampInt(digestRetention, 1, 30),
      briefing_retention_days: clampInt(briefingRetention, 1, 30),
      triage_instructions: triageInstructions,
      grouping: {
        ...grouping,
        grouping_instructions: (grouping.grouping_instructions ?? "").trim(),
      },
    };
  }

  async function loadAll() {
    loadError = "";

    try {
      const [cfgRes, prevRes] = await Promise.all([
        api<AssistantConfig>("GET", "/v1/assistant/config"),
        fetchTriagePromptPreview(),
      ]);

      applyConfig(cfgRes);
      promptPreview = prevRes;
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  function addSettleTier() {
    settleTiers = [
      ...settleTiers,
      {
        id: `tier-${settleTiers.length + 1}`,
        label: "Custom Tier",
        match_expr: 'category == "other"',
        debounce_seconds: 30,
        max_wait_seconds: 90,
        max_events_per_packet: 25,
      },
    ];
  }

  function removeSettleTier(idx: number) {
    settleTiers = settleTiers.filter((_, i) => i !== idx);
  }

  async function savePolicy(ev: Event) {
    ev.preventDefault();
    saving = true;
    loadError = "";

    try {
      const prevEv = rawConfig?.events ?? {};

      const payload = {
        events: {
          ...prevEv,
          quiet_hours_start: quietStart.trim() || "23:00",
          quiet_hours_end: quietEnd.trim() || "07:00",
          timezone: timezone.trim() || "Local",
          triage: buildTriagePatch(),
        },
      };

      const saved = await api<AssistantConfig>("PATCH", "/v1/assistant/config", payload);

      applyConfig(saved);
      promptPreview = await fetchTriagePromptPreview();
      appStore.toast("Triage policy saved", "ok");
      onSaved?.();
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    void loadAll().then(() => {
      initialized = true;
    });
  });

  $effect(() => {
    const _n = refreshNonce;

    if (initialized && _n > 0) {
      void loadAll();
    }
  });
</script>

{#if loading}
  <EmptyState title="Loading Triage Policy…" />
{:else}
  <form class="flex flex-col gap-3.5 text-[13px] min-w-0" onsubmit={(ev) => void savePolicy(ev)}>
    {#if loadError}
      <AlertBanner variant="danger">{loadError}</AlertBanner>
    {/if}

    <Card className="flex flex-col gap-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <strong class="text-sm">Ingress &amp; Settle Tiers</strong>
        <div class="flex flex-wrap items-center gap-4 text-xs">
          <label class="flex items-center gap-1.5 cursor-pointer">
            <input type="checkbox" bind:checked={enabled} />
            <span>Triage Enabled</span>
          </label>
          <label class="flex items-center gap-1.5 cursor-pointer">
            <input type="checkbox" bind:checked={ingestAudit} />
            <span>Ingest <code>audit</code> events</span>
          </label>
        </div>
      </div>

      <div class="flex flex-col gap-2">
        {#each settleTiers as tier, idx (tier.id + idx)}
          <div class="grid grid-cols-[110px_1fr_90px_90px_90px_auto] gap-2 items-center max-md:grid-cols-2 rounded-[8px] border border-border-subtle bg-surface-alt/40 p-2">
            <input class={INPUT_CLS} type="text" placeholder="id" bind:value={tier.id} />
            <input class={`${INPUT_CLS} font-mono text-xs`} type="text" placeholder="match_expr" bind:value={tier.match_expr} />
            <input class={INPUT_CLS} type="number" min="0" bind:value={tier.debounce_seconds} title="Debounce seconds" />
            <input class={INPUT_CLS} type="number" min="0" bind:value={tier.max_wait_seconds} title="Max wait seconds" />
            <input class={INPUT_CLS} type="number" min="1" bind:value={tier.max_events_per_packet} title="Max events per packet" />
            <button type="button" class="btn btn-sm btn-danger" onclick={() => removeSettleTier(idx)}>×</button>
          </div>
        {/each}
        <div>
          <button type="button" class="btn btn-sm" onclick={addSettleTier}>+ Add Settle Tier</button>
        </div>
      </div>
    </Card>

    <Card className="grid grid-cols-3 gap-3 max-md:grid-cols-1">
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Compaction Mode</span>
        <select class={SELECT_CLS} bind:value={compactionMode}>
          <option value="auto">Auto (above {compactMinEvents} ev / {compactMaxChars} chars)</option>
          <option value="always">Always compact</option>
          <option value="off">Off (raw events only)</option>
        </select>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Compaction Model</span>
        <input class={INPUT_CLS} type="text" placeholder="google/gemini-2.5-flash" bind:value={compactionModel} />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Triage Model</span>
        <input class={INPUT_CLS} type="text" placeholder="deepseek/deepseek-v4.1-flash-1214" bind:value={triageModel} />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Research Worker Model</span>
        <input class={INPUT_CLS} type="text" placeholder="anthropic/claude-sonnet-5.5" bind:value={researchModel} />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Compact Threshold (events / chars)</span>
        <div class="grid grid-cols-2 gap-1.5">
          <input class={INPUT_CLS} type="number" min="1" bind:value={compactMinEvents} />
          <input class={INPUT_CLS} type="number" min="200" bind:value={compactMaxChars} />
        </div>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Queue Cap / Context Days / Max Defers</span>
        <div class="grid grid-cols-3 gap-1.5">
          <input class={INPUT_CLS} type="number" min="1" bind:value={maxPending} title="Max pending packets" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={priorContextDays} title="Prior closed briefing context days" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={maxDefers} title="Max defers" />
        </div>
      </label>
    </Card>

    <Card className="grid grid-cols-4 gap-3 max-md:grid-cols-2">
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Board Max Items</span>
        <input class={INPUT_CLS} type="number" min="1" bind:value={boardMaxItems} />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Overflow Mode</span>
        <select class={SELECT_CLS} bind:value={overflowMode}>
          <option value="collapse_fyi">Collapse oldest FYI</option>
          <option value="drop_oldest_fyi">Expire oldest FYI</option>
        </select>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">FYI TTL (GH / Slack / Mail / Agent / RSS / Other h)</span>
        <div class="grid grid-cols-6 gap-1">
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlGithub} title="GitHub TTL hours" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlSlack} title="Slack TTL hours" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlMail} title="Mail TTL hours" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlAgent} title="Agent TTL hours" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlRss} title="RSS TTL hours" />
          <input class={INPUT_CLS} type="number" min="1" bind:value={ttlOther} title="Other TTL hours" />
        </div>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Retention (Digest / Briefing days)</span>
        <div class="grid grid-cols-2 gap-1.5">
          <input class={INPUT_CLS} type="number" min="1" bind:value={digestRetention} />
          <input class={INPUT_CLS} type="number" min="1" bind:value={briefingRetention} />
        </div>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Scheduled Flush Times</span>
        <input class={INPUT_CLS} type="text" placeholder="08:30, 17:30" bind:value={scheduledFlushTimes} />
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Watch Backoff (min) &amp; Max Checks</span>
        <div class="grid grid-cols-[1fr_70px] gap-1.5">
          <input class={INPUT_CLS} type="text" bind:value={watchBackoff} />
          <input class={INPUT_CLS} type="number" min="1" bind:value={watchMaxChecks} />
        </div>
      </label>
      <label class="flex flex-col gap-1">
        <span class="text-xs font-medium text-text-muted">Quiet Hours &amp; Timezone</span>
        <div class="grid grid-cols-3 gap-1">
          <input class={INPUT_CLS} type="text" bind:value={quietStart} />
          <input class={INPUT_CLS} type="text" bind:value={quietEnd} />
          <input class={INPUT_CLS} type="text" bind:value={timezone} />
        </div>
      </label>
      <div class="flex flex-col justify-end gap-1.5 text-xs">
        <label class="flex items-center gap-1.5 cursor-pointer">
          <input type="checkbox" bind:checked={respectQuietHours} />
          <span>Respect Quiet Hours</span>
        </label>
        <label class="flex items-center gap-1.5 cursor-pointer">
          <input type="checkbox" bind:checked={scheduledFlushEnabled} />
          <span>Scheduled Flushes</span>
        </label>
        <label class="flex items-center gap-1.5 cursor-pointer">
          <input type="checkbox" bind:checked={suggestRules} />
          <span>Allow Opt-in Rule Suggestions</span>
        </label>
        <label class="flex items-center gap-1.5 cursor-pointer">
          <input type="checkbox" bind:checked={structuredOutput} />
          <span>Structured JSON Schema Output</span>
        </label>
        <label class="flex items-center gap-1.5 cursor-pointer">
          <input type="checkbox" bind:checked={distillPolicyEnabled} />
          <span>Auto-Distill Editorial Policy</span>
        </label>
      </div>
    </Card>

    <Card className="flex flex-col gap-2.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <strong class="text-sm">Triage Instructions &amp; Verbatim Prompt Preview</strong>
        <button type="button" class="btn btn-sm" onclick={() => { showPrompt = !showPrompt; }}>
          {showPrompt ? "Hide Full System Prompt" : "Inspect Full System Prompt"}
        </button>
      </div>
      <p class="m-0 text-xs text-text-muted">
        Primary editorial rules live in <code>_agent/memory/TRIAGE_POLICY.md</code> under <strong>Streams &amp; Learning</strong>. Keep extra prompt overrides here only as fallback context.
      </p>

      <textarea
        class={`${TEXTAREA_CLS} min-h-[92px] text-xs`}
        placeholder="Explicit instructions for Stage 2 Triage LLM (priority bias, channel routing preferences, team terminology)..."
        bind:value={triageInstructions}
      ></textarea>

      {#if showPrompt && promptPreview}
        <pre class="m-0 p-3 rounded-[8px] border border-border-subtle bg-code-bg font-mono text-[11px] leading-[1.45] whitespace-pre-wrap overflow-x-auto max-h-[340px] overflow-y-auto">{promptPreview.system_prompt}</pre>
      {/if}
    </Card>

    <TriageGroupingSection
      {grouping}
      {refreshNonce}
      onChange={(next) => {
        grouping = next;
      }}
    />

    <div class="flex justify-end">
      <button type="submit" class="btn btn-primary" disabled={saving}>
        {saving ? "Saving Policy…" : "Save Triage Policy"}
      </button>
    </div>
  </form>
{/if}
