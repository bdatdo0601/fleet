<script lang="ts">
  import { onMount } from "svelte";
  import { relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { fetchTriageDecisions, suggestMatchExprFromSubject } from "../../lib/triageRulesApi";
  import type { EventDecision } from "../../lib/triageTypes";
  import {
    INPUT_CLS,
    SELECT_CLS,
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
  import EmptyState from "../ui/EmptyState.svelte";
  import CreateTriageRuleModal from "./CreateTriageRuleModal.svelte";

  interface Props {
    refreshNonce?: number;
    onNavigate?: (hash: string) => void;
  }

  let { refreshNonce = 0, onNavigate }: Props = $props();

  let stage = $state("all");
  let outcome = $state("all");
  let search = $state("");
  let decisions = $state<EventDecision[]>([]);
  let loading = $state(true);
  let loadError = $state("");
  let initialized = false;

  async function loadAll() {
    loadError = "";

    try {
      const res = await fetchTriageDecisions({ stage, outcome, search, limit: 80 });
      decisions = Array.isArray(res?.decisions) ? res.decisions : [];
    } catch (err) {
      loadError = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  function openOverrideModal(dec: EventDecision) {
    appStore.openModal(
      "Create Override Triage Rule",
      CreateTriageRuleModal,
      {
        initialName: `Override ${dec.outcome} (${dec.channel_id || "general"})`,
        initialMatchExpr: suggestMatchExprFromSubject({}),
        initialReason: `Override decision #${dec.id}: ${dec.reason || dec.outcome}`,
        onNavigate,
      },
      { wide: true },
    );
  }

  onMount(() => {
    void loadAll().then(() => {
      initialized = true;
    });
  });

  $effect(() => {
    const _s = stage;
    const _o = outcome;
    const _n = refreshNonce;

    if (initialized) {
      void _s;
      void _o;
      void _n;
      void loadAll();
    }
  });
</script>

<div class="flex flex-col gap-3 min-w-0">
  {#if loadError}
    <AlertBanner variant="danger">{loadError}</AlertBanner>
  {/if}

  <form
    class="flex flex-wrap items-center gap-2"
    onsubmit={(ev) => {
      ev.preventDefault();
      void loadAll();
    }}
  >
    <input
      class={`${INPUT_CLS} flex-1 min-w-[200px]`}
      type="search"
      placeholder="Search reason, digest ID, briefing ID, actor…"
      bind:value={search}
    />
    <select class={SELECT_CLS} bind:value={stage} aria-label="Filter stage">
      <option value="all">All stages</option>
      <option value="ingress">Ingress</option>
      <option value="digest">Digest</option>
      <option value="triage">Triage</option>
      <option value="notify">Notify</option>
      <option value="user">User feedback</option>
    </select>
    <select class={SELECT_CLS} bind:value={outcome} aria-label="Filter outcome">
      <option value="all">All outcomes</option>
      <option value="digest_only">Digest Only</option>
      <option value="surfaced">Surfaced Briefing</option>
      <option value="updated_briefing">Updated Briefing</option>
      <option value="resolved_briefing">Resolved Briefing</option>
      <option value="escalated">Escalated</option>
      <option value="deferred">Deferred</option>
      <option value="open_thread">Opened Thread</option>
      <option value="resolved">Resolved</option>
      <option value="snoozed">Snoozed</option>
      <option value="rule_created">Rule Created</option>
      <option value="rank_lower">Ranked Lower</option>
      <option value="rank_higher">Ranked Higher</option>
      <option value="item_dropped">Dropped Item</option>
    </select>
    <button type="submit" class="btn btn-sm">Search</button>
  </form>

  {#if loading}
    <EmptyState title="Loading decision log…" />
  {:else if decisions.length === 0}
    <EmptyState title="No recorded decisions match this filter." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>When</th>
            <th class={TABLE_TH_CLS}>Stage / Outcome</th>
            <th class={TABLE_TH_CLS}>Actor</th>
            <th class={TABLE_TH_CLS}>Trace Refs</th>
            <th class={TABLE_TH_CLS}>Reason</th>
            <th class={TABLE_TH_CLS}>Override</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each decisions as dec (dec.id)}
            <tr class={TABLE_TR_CLS}>
              <td class={TABLE_TD_CLS} data-label="When">
                <span class="font-mono text-[11px] text-text-soft">{relTime(dec.created_at)}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Stage">
                <div class="flex flex-wrap items-center gap-1">
                  <Badge text={dec.stage} variant="neutral" />
                  <Badge text={dec.outcome} variant={dec.outcome === "escalated" ? "danger" : dec.outcome === "noise" ? "neutral" : "info"} />
                  {#if dec.trust_verdict}
                    <Badge text={dec.trust_verdict} variant={dec.trust_verdict === "untrusted" ? "warn" : "ok"} />
                  {/if}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Actor">
                <span class="font-mono text-[11px] text-text-muted">{dec.actor_type}{dec.actor_id ? `:${dec.actor_id}` : ""}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Refs">
                <div class="flex flex-wrap items-center gap-1 text-[11px] font-mono">
                  {#if dec.digest_id}
                    <button
                      type="button"
                      class="bg-transparent border-0 p-0 text-accent-text hover:underline cursor-pointer"
                      onclick={() => onNavigate?.(`#agent/triage/digests/${encodeURIComponent(dec.digest_id || "")}`)}
                    >
                      {dec.digest_id}
                    </button>
                  {/if}
                  {#if dec.briefing_id}
                    <span class="px-1.5 py-[1px] rounded border border-border-subtle bg-surface-alt/60 text-text-muted">
                      {dec.briefing_id}
                    </span>
                  {/if}
                  {#if dec.topic_id}
                    <button
                      type="button"
                      class="bg-transparent border-0 p-0 text-text-muted hover:underline cursor-pointer"
                      onclick={() => onNavigate?.(`#chat/${encodeURIComponent(dec.channel_id || "general")}?topic=${encodeURIComponent(dec.topic_id || "")}`)}
                    >
                      ${dec.topic_id}
                    </button>
                  {/if}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Reason">
                <span class="text-xs text-text-muted break-words">{dec.reason || "—"}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Override">
                <button type="button" class="btn btn-sm" onclick={() => openOverrideModal(dec)}>
                  + Override Rule
                </button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</div>
