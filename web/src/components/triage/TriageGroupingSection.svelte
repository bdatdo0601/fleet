<script lang="ts">
  import { onMount } from "svelte";
  import {
    createCorrelationRule,
    deleteCorrelationRule,
    fetchCorrelationRules,
    fetchGroupingFeedback,
    simulateCorrelationRule,
    updateCorrelationRule,
  } from "../../lib/chat/briefingTracks";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type {
    BriefingGroupingConfig,
    CorrelationRule,
    CorrelationRuleTestResponse,
    GroupingCalibrationSummary,
  } from "../../lib/triageTypes";
  import { INPUT_CLS, SELECT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    grouping?: BriefingGroupingConfig;
    refreshNonce?: number;
    onChange: (next: BriefingGroupingConfig) => void;
  }

  let { grouping = {}, refreshNonce = 0, onChange }: Props = $props();

  let rules = $state<CorrelationRule[]>([]);
  let calibration = $state<GroupingCalibrationSummary | null>(null);
  let loadingData = $state(true);
  let dataError = $state("");

  let editingRuleId = $state("");
  let ruleName = $state("");
  let ruleMatchExpr = $state("");
  let ruleAction = $state<"extract_key" | "group_by_key" | "never_group">("group_by_key");
  let ruleKeyPrefix = $state("");
  let ruleExtractRegex = $state("");
  let ruleTargetKind = $state("");
  let ruleReason = $state("");
  let ruleSaving = $state(false);
  let simulating = $state(false);
  let simResult = $state<CorrelationRuleTestResponse | null>(null);
  let initialized = false;

  function patchGrouping(patch: Partial<BriefingGroupingConfig>) {
    onChange({
      ...grouping,
      ...patch,
    });
  }

  function resetDraft() {
    editingRuleId = "";
    ruleName = "";
    ruleMatchExpr = "";
    ruleAction = "group_by_key";
    ruleKeyPrefix = "";
    ruleExtractRegex = "";
    ruleTargetKind = "";
    ruleReason = "";
    simResult = null;
  }

  function editRule(rule: CorrelationRule) {
    editingRuleId = rule.id;
    ruleName = rule.name;
    ruleMatchExpr = rule.match_expr;

    if (rule.action === "extract_key" || rule.action === "never_group") {
      ruleAction = rule.action;
    } else {
      ruleAction = "group_by_key";
    }

    ruleKeyPrefix = rule.key_prefix ?? "";
    ruleExtractRegex = rule.extract_regex ?? "";
    ruleTargetKind = rule.target_kind ?? "";
    ruleReason = rule.reason ?? "";
    simResult = null;
  }

  async function loadGroupingState() {
    loadingData = true;
    dataError = "";

    try {
      const [rulesRes, feedbackRes] = await Promise.all([
        fetchCorrelationRules(),
        fetchGroupingFeedback(100),
      ]);

      rules = Array.isArray(rulesRes?.rules) ? rulesRes.rules : [];
      calibration = feedbackRes ?? null;
    } catch (err) {
      dataError = readErrorMessage(err);
    } finally {
      loadingData = false;
    }
  }

  function buildDraftRule() {
    return {
      name: ruleName.trim(),
      match_expr: ruleMatchExpr.trim(),
      action: ruleAction,
      key_prefix: ruleKeyPrefix.trim(),
      extract_regex: ruleExtractRegex.trim(),
      target_kind: ruleTargetKind.trim(),
      reason: ruleReason.trim(),
      enabled: true,
    } satisfies Partial<CorrelationRule>;
  }

  async function handleSimulateRule() {
    simulating = true;
    dataError = "";

    try {
      simResult = await simulateCorrelationRule(buildDraftRule(), 50);
    } catch (err) {
      dataError = readErrorMessage(err);
    } finally {
      simulating = false;
    }
  }

  async function handleSaveRule() {
    ruleSaving = true;
    dataError = "";

    try {
      const payload = buildDraftRule();

      if (editingRuleId) {
        await updateCorrelationRule(editingRuleId, payload);
        appStore.toast("Updated correlation rule", "ok");
      } else {
        await createCorrelationRule(payload);
        appStore.toast("Added correlation rule", "ok");
      }

      resetDraft();
      await loadGroupingState();
    } catch (err) {
      dataError = readErrorMessage(err);
    } finally {
      ruleSaving = false;
    }
  }

  async function handleToggleRule(rule: CorrelationRule) {
    try {
      await updateCorrelationRule(rule.id, { ...rule, enabled: !rule.enabled });
      await loadGroupingState();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    }
  }

  async function handleDeleteRule(id: string) {
    try {
      await deleteCorrelationRule(id);
      appStore.toast("Removed correlation rule", "ok");
      await loadGroupingState();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    }
  }

  onMount(() => {
    void loadGroupingState().then(() => {
      initialized = true;
    });
  });

  $effect(() => {
    const _n = refreshNonce;

    if (initialized && _n > 0) {
      void loadGroupingState();
    }
  });
</script>

<Card className="flex flex-col gap-3">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <strong class="text-sm">Multi-Track Briefing Grouping Policy</strong>
    <div class="flex flex-wrap items-center gap-4 text-xs">
      <label class="flex items-center gap-1.5 cursor-pointer">
        <input
          type="checkbox"
          checked={grouping.enabled !== false}
          onchange={(ev) => patchGrouping({ enabled: ev.currentTarget.checked })}
        />
        <span>Grouping Enabled</span>
      </label>
      <label class="flex items-center gap-1.5 cursor-pointer">
        <input
          type="checkbox"
          checked={grouping.jev_enabled !== false}
          onchange={(ev) => patchGrouping({ jev_enabled: ev.currentTarget.checked })}
        />
        <span>Jev Semantic Classifier</span>
      </label>
    </div>
  </div>

  <div class="grid grid-cols-5 gap-2.5 max-md:grid-cols-2">
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Jev Auto-Attach</span>
      <input
        class={INPUT_CLS}
        type="number"
        min="0.1"
        max="0.99"
        step="0.05"
        value={grouping.jev_auto_attach_threshold ?? 0.85}
        onchange={(ev) => patchGrouping({ jev_auto_attach_threshold: Number(ev.currentTarget.value) })}
      />
    </label>
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Jev Min Margin</span>
      <input
        class={INPUT_CLS}
        type="number"
        min="0"
        max="0.5"
        step="0.05"
        value={grouping.jev_auto_attach_margin ?? 0.15}
        onchange={(ev) => patchGrouping({ jev_auto_attach_margin: Number(ev.currentTarget.value) })}
      />
    </label>
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Jev Suggest Chip</span>
      <input
        class={INPUT_CLS}
        type="number"
        min="0.1"
        max="0.99"
        step="0.05"
        value={grouping.jev_suggest_threshold ?? 0.55}
        onchange={(ev) => patchGrouping({ jev_suggest_threshold: Number(ev.currentTarget.value) })}
      />
    </label>
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Untrusted Semantic</span>
      <select
        class={SELECT_CLS}
        value={grouping.untrusted_semantic_mode || "suggest_only"}
        onchange={(ev) => {
          const val = ev.currentTarget.value;
          patchGrouping({ untrusted_semantic_mode: val === "high_jev" ? "high_jev" : "suggest_only" });
        }}
      >
        <option value="suggest_only">Suggest Only</option>
        <option value="high_jev">High Jev Auto-Attach</option>
      </select>
    </label>
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Max Tracks / Card</span>
      <input
        class={INPUT_CLS}
        type="number"
        min="1"
        max="20"
        value={grouping.max_tracks_per_briefing ?? 8}
        onchange={(ev) => patchGrouping({ max_tracks_per_briefing: Number(ev.currentTarget.value) })}
      />
    </label>
  </div>

  <label class="flex flex-col gap-1">
    <span class="text-xs font-medium text-text-muted">Grouping Instructions</span>
    <textarea
      class={`${TEXTAREA_CLS} min-h-[68px] text-xs`}
      placeholder="Explicit rules guiding Stage 2 Triage when merging Tracks into Briefings..."
      value={grouping.grouping_instructions ?? ""}
      oninput={(ev) => patchGrouping({ grouping_instructions: ev.currentTarget.value })}
    ></textarea>
  </label>
</Card>

<Card className="flex flex-col gap-3">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <strong class="text-sm">Cross-Stream Correlation Rules &amp; Dry-Run Simulator</strong>
    <span class="text-xs text-text-soft">{rules.length} rule{rules.length === 1 ? "" : "s"}</span>
  </div>

  {#if dataError}
    <AlertBanner variant="danger">{dataError}</AlertBanner>
  {/if}

  {#if rules.length > 0}
    <div class="flex flex-col gap-1.5">
      {#each rules as rule (rule.id)}
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt/40 px-2.5 py-2 text-xs">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0">
            <Badge text={rule.action} variant="info" />
            <Badge text={rule.origin || "user"} variant={rule.origin === "agent" ? "warn" : "neutral"} />
            <span class="font-medium text-text">{rule.name}</span>
            <code class="font-mono text-[11px] text-text-muted">{rule.match_expr}</code>
            {#if rule.key_prefix}
              <Badge text={`key:${rule.key_prefix}`} variant="neutral" />
            {/if}
            {#if rule.target_kind}
              <Badge text={`kind:${rule.target_kind}`} variant="neutral" />
            {/if}
            <span class="text-[11px] text-text-soft">{rule.hit_count} hits</span>
          </div>
          <div class="flex items-center gap-1.5">
            <button type="button" class="btn btn-sm" onclick={() => void handleToggleRule(rule)}>
              {rule.enabled ? "Enabled" : "Disabled"}
            </button>
            <button type="button" class="btn btn-sm" onclick={() => editRule(rule)}>Edit</button>
            <button type="button" class="btn btn-sm btn-danger" onclick={() => void handleDeleteRule(rule.id)}>
              Delete
            </button>
          </div>
        </div>
      {/each}
    </div>
  {:else if !loadingData}
    <div class="text-xs text-text-soft">No custom correlation rules configured yet.</div>
  {/if}

  <div class="grid grid-cols-3 gap-2 max-md:grid-cols-1 rounded-[8px] border border-border-subtle bg-surface-alt/25 p-2.5">
    <input class={INPUT_CLS} type="text" placeholder="Rule name" bind:value={ruleName} />
    <input class={`${INPUT_CLS} font-mono text-xs`} type="text" placeholder='match_expr (e.g. category == "slack")' bind:value={ruleMatchExpr} />
    <select class={SELECT_CLS} bind:value={ruleAction}>
      <option value="group_by_key">group_by_key</option>
      <option value="extract_key">extract_key</option>
      <option value="never_group">never_group</option>
    </select>
    <input class={INPUT_CLS} type="text" placeholder="key_prefix (e.g. ticket)" bind:value={ruleKeyPrefix} />
    <input class={`${INPUT_CLS} font-mono text-xs`} type="text" placeholder="extract_regex (e.g. ENG-([0-9]+))" bind:value={ruleExtractRegex} />
    <input class={INPUT_CLS} type="text" placeholder="target_kind (for never_group)" bind:value={ruleTargetKind} />

    <div class="col-span-3 max-md:col-span-1 flex flex-wrap items-center justify-between gap-2 pt-1">
      <input class={`${INPUT_CLS} flex-1 min-w-[180px]`} type="text" placeholder="Reason note (optional)" bind:value={ruleReason} />
      <div class="flex items-center gap-1.5">
        {#if editingRuleId}
          <button type="button" class="btn btn-sm" onclick={resetDraft}>Cancel</button>
        {/if}
        <button type="button" class="btn btn-sm" disabled={simulating} onclick={() => void handleSimulateRule()}>
          {simulating ? "Simulating…" : "Simulate"}
        </button>
        <button type="button" class="btn btn-sm btn-primary" disabled={ruleSaving} onclick={() => void handleSaveRule()}>
          {ruleSaving ? "Saving…" : editingRuleId ? "Update Rule" : "Add Rule"}
        </button>
      </div>
    </div>
  </div>

  {#if simResult}
    <div class="rounded-[8px] border border-border-subtle bg-surface-alt/45 p-2.5 flex flex-col gap-1.5 text-xs">
      <div class="font-medium text-text">
        Simulation matched {simResult.matched_count} / {simResult.total_checked} recent digests
      </div>
      {#each simResult.samples.slice(0, 5) as sample (`${sample.digest_id}:${sample.created_at}`)}
        <div class="flex flex-wrap items-center gap-1.5 text-text-muted">
          <Badge text={sample.category} variant="neutral" />
          <span class="text-text">{sample.title || sample.digest_id}</span>
          {#if sample.extracted_keys && sample.extracted_keys.length > 0}
            <code class="font-mono text-[11px]">{sample.extracted_keys.join(", ")}</code>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</Card>

<Card className="flex flex-col gap-2.5">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <strong class="text-sm">Grouping Calibration &amp; Feedback</strong>
    <button type="button" class="btn btn-sm" disabled={loadingData} onclick={() => void loadGroupingState()}>
      {loadingData ? "Refreshing…" : "Refresh Calibration"}
    </button>
  </div>

  {#if calibration}
    {@const buckets = calibration.jev_buckets ?? []}
    {@const recs = calibration.recommendations ?? []}
    {@const lessons = calibration.recent_lessons ?? []}
    <div class="flex flex-wrap items-center gap-2 text-xs">
      <Badge text={`Auto-attached: ${calibration.auto_attached}`} variant="info" />
      <Badge text={`Suggested: ${calibration.suggested}`} variant="neutral" />
      <Badge text={`Merged: ${calibration.user_merged}`} variant="ok" />
      <Badge text={`Split: ${calibration.user_split}`} variant={calibration.user_split > 0 ? "warn" : "neutral"} />
      <Badge text={`Accepted: ${calibration.user_accepted}`} variant="ok" />
      <Badge text={`Rejected: ${calibration.user_rejected}`} variant={calibration.user_rejected > 0 ? "warn" : "neutral"} />
      <Badge text={`Exclusions: ${calibration.exclusions_count}`} variant="neutral" />
    </div>

    {#if buckets.length > 0}
      <div class="flex flex-wrap gap-2 text-[11px] text-text-muted">
        {#each buckets as bucket (bucket.bucket)}
          <span class="px-2 py-1 rounded-[6px] border border-border-subtle bg-surface-alt/40 font-mono">
            Jev {bucket.bucket}: {bucket.total} total · {bucket.splits} split · {bucket.accepted}/{bucket.rejected} link
          </span>
        {/each}
      </div>
    {/if}

    {#if recs.length > 0}
      <ul class="m-0 pl-4 list-disc flex flex-col gap-1 text-xs text-text-muted">
        {#each recs as rec, idx (`${idx}:${rec}`)}
          <li>{rec}</li>
        {/each}
      </ul>
    {/if}

    {#if lessons.length > 0}
      <div class="flex flex-col gap-1 text-[11px] text-text-soft">
        <span class="font-medium text-text-muted">Recent User Split / Merge Lessons</span>
        {#each lessons.slice(0, 5) as lesson, idx (`${idx}:${lesson}`)}
          <div>· {lesson}</div>
        {/each}
      </div>
    {/if}
  {/if}
</Card>
