<script lang="ts">
  import { onMount } from "svelte";
  import { relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    acceptTriageSuggestion,
    deleteTriageRule,
    dismissTriageSuggestion,
    fetchTriageRules,
    fetchTriageSuggestions,
    reorderTriageRules,
    resetBuiltinTriageRules,
    simulateTriageRule,
    upsertTriageRule,
  } from "../../lib/triageRulesApi";
  import type { RuleTestResponse, TriageRule, TriageRuleSuggestion } from "../../lib/triageTypes";
  import {
    INPUT_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import CreateTriageRuleModal from "./CreateTriageRuleModal.svelte";

  interface Props {
    refreshNonce?: number;
    onNavigate?: (hash: string) => void;
  }

  let { refreshNonce = 0, onNavigate }: Props = $props();

  type RuleFilter = "all" | "builtin" | "user" | "temporary";

  let rules = $state<TriageRule[]>([]);
  let suggestions = $state<TriageRuleSuggestion[]>([]);
  let loading = $state(true);
  let loadError = $state("");
  let filter = $state<RuleFilter>("all");
  let busyId = $state("");
  let simExpr = $state("");
  let simBusy = $state(false);
  let simRes = $state<RuleTestResponse | null>(null);
  let simError = $state("");
  let initialized = false;

  const filteredRules = $derived.by(() => {
    if (filter === "builtin") {
      return rules.filter((r) => r.origin === "builtin");
    }

    if (filter === "user") {
      return rules.filter((r) => r.origin !== "builtin");
    }

    if (filter === "temporary") {
      return rules.filter((r) => Boolean(r.expires_at));
    }

    return rules;
  });

  const filterItems = $derived([
    { id: "all" as const, label: "All", count: rules.length },
    { id: "builtin" as const, label: "Built-in", count: rules.filter((r) => r.origin === "builtin").length },
    { id: "user" as const, label: "User", count: rules.filter((r) => r.origin !== "builtin").length },
    { id: "temporary" as const, label: "Temporary", count: rules.filter((r) => Boolean(r.expires_at)).length },
  ]);

  async function loadAll() {
    loadError = "";

    try {
      const [rulesRes, sugRes] = await Promise.all([
        fetchTriageRules(),
        fetchTriageSuggestions("pending", 30),
      ]);

      rules = Array.isArray(rulesRes?.rules) ? rulesRes.rules : [];
      suggestions = Array.isArray(sugRes?.suggestions) ? sugRes.suggestions : [];
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  function openNewRule(seed?: Partial<TriageRule>) {
    appStore.openModal(
      seed?.id ? `Edit Rule · ${seed.name}` : "New Triage Rule",
      CreateTriageRuleModal,
      {
        initialName: seed?.name || "",
        initialMatchExpr: seed?.match_expr || "",
        initialAction: seed?.action || "noise",
        initialChannel: seed?.action_params?.channel || "",
        initialReason: seed?.reason || "",
        onSaved: () => {
          void loadAll();
        },
        onNavigate,
      },
      { wide: true },
    );
  }

  async function toggleEnabled(rule: TriageRule) {
    busyId = rule.id;

    try {
      await upsertTriageRule({
        ...rule,
        enabled: !rule.enabled,
      });
      await loadAll();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  async function moveRule(index: number, delta: -1 | 1) {
    const ids = rules.map((r) => r.id);
    const target = index + delta;

    if (target < 0 || target >= ids.length) {
      return;
    }

    const [moved] = ids.splice(index, 1);
    ids.splice(target, 0, moved);
    busyId = moved;

    try {
      const res = await reorderTriageRules(ids);
      rules = res.rules;
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  async function removeRule(rule: TriageRule) {
    const ok = await appStore.confirmDialog(
      "Delete Triage Rule",
      `Delete "${rule.name}"? Built-in rules can be restored later with Reset Built-ins.`,
      "Delete Rule",
      true,
    );

    if (!ok) {
      return;
    }

    busyId = rule.id;

    try {
      await deleteTriageRule(rule.id);
      await loadAll();
      appStore.toast("Rule deleted", "ok");
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  async function resetBuiltins() {
    const ok = await appStore.confirmDialog(
      "Reset Built-in Rules",
      "Restore default built-in rules? Custom user rules remain unchanged.",
      "Reset Built-ins",
      false,
    );

    if (!ok) {
      return;
    }

    busyId = "__reset";

    try {
      const res = await resetBuiltinTriageRules();
      rules = res.rules;
      appStore.toast("Built-in triage rules restored", "ok");
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  async function runSimulator(ev: Event) {
    ev.preventDefault();

    if (!simExpr.trim()) {
      return;
    }

    simBusy = true;
    simError = "";

    try {
      simRes = await simulateTriageRule(simExpr.trim(), 60);
    } catch (err) {
      simError = readErrorMessage(err);
      simRes = null;
    } finally {
      simBusy = false;
    }
  }

  async function handleSuggestion(id: string, kind: "accept" | "dismiss") {
    busyId = id;

    try {
      if (kind === "accept") {
        await acceptTriageSuggestion(id);
        appStore.toast("Suggestion added as triage rule", "ok");
      } else {
        await dismissTriageSuggestion(id);
        appStore.toast("Suggestion dismissed", "ok");
      }

      await loadAll();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      busyId = "";
    }
  }

  function actionBadgeVariant(act: string) {
    if (act === "escalate_topic") {
      return "danger" as const;
    }

    if (act === "resolve_briefing") {
      return "ok" as const;
    }

    if (act === "noise") {
      return "neutral" as const;
    }

    if (act === "pass_to_llm") {
      return "warn" as const;
    }

    return "info" as const;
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

<div class="flex flex-col gap-3.5 min-w-0">
  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  {#if suggestions.length > 0}
    <Card className="flex flex-col gap-2">
      <div class="text-xs font-semibold uppercase tracking-[0.04em] text-text-soft">
        Pending Rule Suggestions ({suggestions.length})
      </div>
      {#each suggestions as sug (sug.id)}
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt/50 px-3 py-2 text-xs">
          <div class="flex flex-col gap-0.5 min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-1.5">
              <strong>{sug.name}</strong>
              <Badge text={sug.action} variant={actionBadgeVariant(sug.action)} />
            </div>
            <code class="font-mono text-[11px] text-text-muted break-all">{sug.match_expr}</code>
            {#if sug.reason}
              <span class="text-text-soft">{sug.reason}</span>
            {/if}
          </div>
          <div class="flex items-center gap-1.5">
            <button type="button" class="btn btn-sm btn-primary" disabled={busyId === sug.id} onclick={() => void handleSuggestion(sug.id, "accept")}>
              Accept
            </button>
            <button type="button" class="btn btn-sm" disabled={busyId === sug.id} onclick={() => void handleSuggestion(sug.id, "dismiss")}>
              Dismiss
            </button>
          </div>
        </div>
      {/each}
    </Card>
  {/if}

  <div class="flex flex-wrap items-center justify-between gap-2">
    <FilterChips
      items={filterItems}
      active={filter}
      ariaLabel="Filter triage rules"
      onSelect={(next) => {
        filter = next;
      }}
    />

    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" disabled={busyId === "__reset"} onclick={() => void resetBuiltins()}>
        Reset Built-ins
      </button>
      <button type="button" class="btn btn-sm btn-primary" onclick={() => openNewRule()}>
        + New Rule
      </button>
    </div>
  </div>

  {#if loading}
    <EmptyState title="Loading triage rules…" />
  {:else if filteredRules.length === 0}
    <EmptyState title="No triage rules match this filter." description="Built-in and user rules run deterministically (0 LLM tokens) before Stage 2 LLM reasoning." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Order</th>
            <th class={TABLE_TH_CLS}>On</th>
            <th class={TABLE_TH_CLS}>Rule &amp; Expression</th>
            <th class={TABLE_TH_CLS}>Action</th>
            <th class={TABLE_TH_CLS}>Hits</th>
            <th class={TABLE_TH_CLS}>Controls</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each filteredRules as rule, idx (rule.id)}
            <tr class={TABLE_TR_CLS}>
              <td class={TABLE_TD_CLS} data-label="Order">
                <div class="flex items-center gap-1">
                  <span class="font-mono text-xs text-text-muted">{rule.position}</span>
                  {#if filter === "all"}
                    <button type="button" class="btn btn-sm px-1.5 py-0.5 text-[11px]" disabled={idx === 0 || busyId === rule.id} onclick={() => void moveRule(idx, -1)} aria-label="Move rule up">↑</button>
                    <button type="button" class="btn btn-sm px-1.5 py-0.5 text-[11px]" disabled={idx === filteredRules.length - 1 || busyId === rule.id} onclick={() => void moveRule(idx, 1)} aria-label="Move rule down">↓</button>
                  {/if}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Enabled">
                <input
                  type="checkbox"
                  checked={rule.enabled}
                  disabled={busyId === rule.id}
                  aria-label={`Toggle ${rule.name}`}
                  onchange={() => void toggleEnabled(rule)}
                />
              </td>
              <td class={TABLE_TD_CLS} data-label="Rule">
                <div class="flex flex-col gap-1 min-w-0">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="font-semibold text-text">{rule.name}</span>
                    <Badge text={rule.origin === "builtin" ? "built-in" : "user"} variant={rule.origin === "builtin" ? "info" : "neutral"} />
                    {#if rule.expires_at}
                      <Badge text={`expires ${relTime(rule.expires_at)}`} variant="warn" />
                    {/if}
                  </div>
                  <code class="font-mono text-[11px] text-text-muted break-all">{rule.match_expr}</code>
                  {#if rule.reason}
                    <span class="text-[11px] text-text-soft">{rule.reason}</span>
                  {/if}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Action">
                <div class="flex flex-wrap items-center gap-1">
                  <Badge text={rule.action} variant={actionBadgeVariant(rule.action)} />
                  {#if rule.action_params?.channel}
                    <span class="font-mono text-[11px] text-text-soft">#{rule.action_params.channel}</span>
                  {/if}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Hits">
                <span class="font-mono text-xs tabular-nums">{rule.hit_count ?? 0}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Controls">
                <div class="flex flex-wrap items-center gap-1">
                  <button type="button" class="btn btn-sm" onclick={() => { simExpr = rule.match_expr; }}>
                    Test
                  </button>
                  <button type="button" class="btn btn-sm btn-danger" disabled={busyId === rule.id} onclick={() => void removeRule(rule)}>
                    Delete
                  </button>
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}

  <Card className="flex flex-col gap-2.5">
    <div class="text-xs font-semibold uppercase tracking-[0.04em] text-text-soft">
      Dry-Run Rule Simulator
    </div>
    <form class="flex flex-wrap items-center gap-2" onsubmit={(ev) => void runSimulator(ev)}>
      <input
        class={`${INPUT_CLS} flex-1 min-w-[220px] font-mono text-xs`}
        type="text"
        placeholder='e.g. source == "github" && severity == "error"'
        bind:value={simExpr}
      />
      <button type="submit" class="btn btn-sm btn-primary" disabled={simBusy || !simExpr.trim()}>
        {simBusy ? "Testing…" : "Simulate Against Recent Packets"}
      </button>
    </form>
    {#if simError}
      <AlertBanner variant="danger">{simError}</AlertBanner>
    {/if}
    {#if simRes}
      <div class="text-xs text-text-muted">
        Matched <strong>{simRes.matched_count}</strong> / {simRes.total_checked} recent packet(s).
      </div>
      {#if simRes.samples && simRes.samples.length > 0}
        <ul class="m-0 pl-4 list-disc text-xs flex flex-col gap-1 text-text-muted">
          {#each simRes.samples.slice(0, 8) as s, i (`${s.digest_id || s.id || i}`)}
            <li>
              <span class="font-mono text-[11px]">{s.event_type || s.type || s.subject}</span>
              {#if s.title} — {s.title}{/if}
            </li>
          {/each}
        </ul>
      {/if}
    {/if}
  </Card>
</div>
