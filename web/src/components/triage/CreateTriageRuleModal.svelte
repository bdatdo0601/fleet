<script lang="ts">
  import { untrack } from "svelte";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    simulateTriageRule,
    suggestMatchExprFromSubject,
    upsertTriageRule,
  } from "../../lib/triageRulesApi";
  import type { RuleTestResponse, TriageRule } from "../../lib/triageTypes";
  import { INPUT_CLS, SELECT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    initialName?: string;
    initialMatchExpr?: string;
    initialAction?: TriageRule["action"];
    initialChannel?: string;
    initialReason?: string;
    briefingId?: string;
    category?: string;
    subject?: string;
    traceKey?: string;
    onSaved?: (rule: TriageRule) => void;
    onNavigate?: (hash: string) => void;
  }

  let {
    initialName = "",
    initialMatchExpr = "",
    initialAction = "noise",
    initialChannel = "",
    initialReason = "",
    briefingId = "",
    category = "",
    subject = "",
    traceKey = "",
    onSaved,
    onNavigate,
  }: Props = $props();

  let name = $state(untrack(() => initialName || `Rule for ${subject || category || "events"}`));

  let matchExpr = $state(
    untrack(() => initialMatchExpr || suggestMatchExprFromSubject({ category, subject, traceKey })),
  );

  let action = $state<TriageRule["action"]>(untrack(() => initialAction));

  let channel = $state(untrack(() => initialChannel));
  let ttlHours = $state("0");

  let reason = $state(
    untrack(() => initialReason || (briefingId ? `Created from briefing ${briefingId}` : "")),
  );

  let saving = $state(false);
  let simulating = $state(false);

  let simResult = $state<RuleTestResponse | null>(null);
  let errorMsg = $state("");

  async function runSimulate() {
    if (!matchExpr.trim()) {
      return;
    }

    simulating = true;
    errorMsg = "";

    try {
      simResult = await simulateTriageRule(matchExpr.trim(), 50);
    } catch (err) {
      errorMsg = readErrorMessage(err);
      simResult = null;
    } finally {
      simulating = false;
    }
  }

  async function submitRule(ev: Event) {
    ev.preventDefault();

    if (!(name.trim() && matchExpr.trim())) {
      errorMsg = "Rule name and match expression are required.";

      return;
    }

    saving = true;
    errorMsg = "";

    try {
      const hrs = Number.parseInt(ttlHours, 10) || 0;

      const expiresAt =
        hrs > 0 ? new Date(Date.now() + hrs * 3600 * 1000).toISOString() : undefined;

      const actionParams: TriageRule["action_params"] = {};

      if (channel.trim() && (action === "escalate_topic" || action === "surface_briefing" || action === "pass_to_llm")) {
        actionParams.channel = channel.trim();
      }

      if (action === "noise" && hrs > 0) {
        actionParams.defer_minutes = hrs * 60;
      }

      const res = await upsertTriageRule({
        name: name.trim(),
        enabled: true,
        match_expr: matchExpr.trim(),
        action,
        action_params: actionParams,
        reason: reason.trim() || undefined,
        expires_at: expiresAt,
      });

      appStore.toast(`Saved triage rule "${res.rule.name}"`, "ok");
      onSaved?.(res.rule);
      appStore.closeModal();
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<form class="flex flex-col gap-3 text-[13px]" onsubmit={(ev) => void submitRule(ev)}>
  {#if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {/if}

  <label class="flex flex-col gap-1">
    <span class="text-xs font-medium text-text-muted">Rule Name</span>
    <input class={INPUT_CLS} type="text" bind:value={name} required />
  </label>

  <div class="grid grid-cols-2 gap-2.5 max-sm:grid-cols-1">
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Action</span>
      <select class={SELECT_CLS} bind:value={action}>
        <option value="noise">Drop as Noise</option>
        <option value="resolve_briefing">Auto-Resolve Matching Briefing</option>
        <option value="surface_briefing">Surface in Briefing</option>
        <option value="escalate_topic">Escalate to Topic</option>
        <option value="defer_to_schedule">Defer to Scheduled Briefing</option>
        <option value="pass_to_llm">Pass to Triage LLM with Constraints</option>
      </select>
    </label>

    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Expiry</span>
      <select class={SELECT_CLS} bind:value={ttlHours}>
        <option value="0">Permanent</option>
        <option value="24">24 hours</option>
        <option value="168">7 days</option>
        <option value="720">30 days</option>
      </select>
    </label>
  </div>

  <label class="flex flex-col gap-1">
    <span class="text-xs font-medium text-text-muted">Match Expression (`expr-lang`)</span>
    <textarea class={`${TEXTAREA_CLS} font-mono text-xs min-h-[68px]`} bind:value={matchExpr} required></textarea>
    <span class="text-[11px] text-text-soft">
      Fields: <code>type</code>, <code>source</code>, <code>severity</code>, <code>category</code>, <code>subject</code>, <code>trace_key</code>, <code>has_active_briefing</code>, <code>conv_is_self</code>, <code>conv_signal</code>
    </span>
  </label>

  <div class="grid grid-cols-2 gap-2.5 max-sm:grid-cols-1">
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Channel Override (optional)</span>
      <input class={INPUT_CLS} type="text" placeholder="general, work…" bind:value={channel} />
    </label>
    <label class="flex flex-col gap-1">
      <span class="text-xs font-medium text-text-muted">Reason / Note</span>
      <input class={INPUT_CLS} type="text" placeholder="Why this rule exists" bind:value={reason} />
    </label>
  </div>

  {#if simResult}
    <div class="rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs">
      Dry-run matched <strong>{simResult.matched_count}</strong> of {simResult.total_checked} recent packet(s).
    </div>
  {/if}

  <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" class="btn btn-sm" disabled={simulating || saving} onclick={() => void runSimulate()}>
        {simulating ? "Testing…" : "Dry-Run Test"}
      </button>
      <button
        type="button"
        class="btn btn-sm"
        onclick={() => {
          appStore.closeModal();
          if (onNavigate) {
            onNavigate("#agent/triage/rules");
          } else {
            appStore.navigate("#agent/triage/rules");
          }
        }}
      >
        Open All Rules →
      </button>
    </div>

    <div class="flex items-center gap-2">
      <button type="button" class="btn btn-sm" disabled={saving} onclick={() => appStore.closeModal()}>
        Cancel
      </button>
      <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>
        {saving ? "Saving…" : "Save Triage Rule"}
      </button>
    </div>
  </div>
</form>
