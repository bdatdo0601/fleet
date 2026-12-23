<script lang="ts">
  import { onMount } from "svelte";
  import Badge from "../components/Badge.svelte";
  import TriageDecisionsTab from "../components/triage/TriageDecisionsTab.svelte";
  import TriageDigestsTab from "../components/triage/TriageDigestsTab.svelte";
  import TriageIntelligenceTab from "../components/triage/TriageIntelligenceTab.svelte";
  import TriagePolicyTab from "../components/triage/TriagePolicyTab.svelte";
  import TriageRulesTab from "../components/triage/TriageRulesTab.svelte";
  import TriageWorkstreamsSection from "../components/triage/TriageWorkstreamsSection.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { relTime } from "../lib/api";
  import { readErrorMessage } from "../lib/decode";
  import { appStore } from "../lib/stores/app.svelte";
  import { subscribeFleetSSE } from "../lib/stores/appSse";
  import { fetchTriageStatus, runTriageNow } from "../lib/triageRulesApi";
  import type { TriageStatus } from "../lib/triageTypes";
  import type { NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let {
    ctx,
    subRoute = "",
    embedded = false,
    hashPrefix = "#agent/triage",
  }: Props = $props();

  type TriageTabId = "rules" | "workstreams" | "digests" | "policy" | "intelligence" | "decisions";

  const activeSub = $derived((subRoute || "").trim());

  function makeParsedTab(tab: TriageTabId, digestId = '') {
    return { tab, digestId };
  }

  const parsed = $derived.by(() => {
    const clean = activeSub.toLowerCase();

    if (clean === "workstreams" || clean.startsWith("workstreams/")) {
      return makeParsedTab("workstreams");
    }

    if (clean === "digests" || clean.startsWith("digests/")) {
      return makeParsedTab("digests", activeSub.slice("digests".length).replace(/^\//, ""));
    }

    if (clean === "policy" || clean.startsWith("policy/")) {
      return makeParsedTab("policy");
    }

    if (clean === "intelligence" || clean.startsWith("intelligence/")) {
      return makeParsedTab("intelligence");
    }

    if (clean === "decisions" || clean.startsWith("decisions/")) {
      return makeParsedTab("decisions");
    }

    return makeParsedTab("rules");
  });

  const tabs: readonly { id: TriageTabId; label: string }[] = [
    { id: "rules", label: "Rules" },
    { id: "workstreams", label: "Workstreams" },
    { id: "digests", label: "Digests & Queue" },
    { id: "policy", label: "Policy & Prompt" },
    { id: "intelligence", label: "Streams & Learning" },
    { id: "decisions", label: "Decision Log" },
  ];

  let status = $state<TriageStatus | null>(null);
  let statusError = $state("");
  let running = $state(false);
  let refreshNonce = $state(0);

  function navigateTab(next: TriageTabId) {
    const hash = next === "rules" ? `${hashPrefix}/rules` : `${hashPrefix}/${next}`;

    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  async function loadStatus() {
    statusError = "";

    try {
      status = await fetchTriageStatus();
    } catch (err) {
      statusError = readErrorMessage(err);
    }
  }

  async function triggerSweep() {
    if (running) {
      return;
    }

    running = true;

    try {
      const res = await runTriageNow("sweep");
      status = res.status;
      refreshNonce += 1;
      appStore.toast(
        `Triage reviewed ${res.status.reviewed_count ?? 0} packet(s).`,
        "ok",
      );
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      running = false;
    }
  }

  const TRIAGE_SSE_TYPES = [
    "triage_updated",
    "digest_updated",
    "briefing_updated",
    "config_updated",
    "inbox_updated",
    "approval",
    "approval_decided",
  ] as const;

  onMount(() => {
    void loadStatus();

    return subscribeFleetSSE(TRIAGE_SSE_TYPES, () => {
      void loadStatus();
      refreshNonce += 1;
    });
  });
</script>

<div class="flex flex-col gap-3.5 min-w-0">
  {#if !embedded}
    <header class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h1 class="fn-heading m-0 text-[20px] font-bold">Triage Engine</h1>
        <p class="m-0 mt-0.5 text-[13px] text-text-soft">
          Single-path Event → Digest → Triage → Briefing rules, packet queue, policy, and audit trail
        </p>
      </div>
    </header>
  {/if}

  <Card padding="compact" className="flex flex-wrap items-center justify-between gap-2.5">
    <div class="flex flex-wrap items-center gap-2 text-xs min-w-0">
      <Badge
        text={status?.enabled === false ? "Paused" : "Active"}
        variant={status?.enabled === false ? "warn" : "ok"}
      />
      <span class="font-mono tabular-nums text-text-muted">
        Ready: <strong>{status?.ready_count ?? 0}</strong> · Settling: <strong>{status?.settling_count ?? 0}</strong> · Deferred: <strong>{status?.deferred_count ?? 0}</strong> · Live Briefings: <strong>{status?.open_count ?? 0}</strong>
      </span>
      {#if status?.last_run_at}
        <span class="text-text-soft">Last sweep {relTime(status.last_run_at)}</span>
      {/if}
      {#if status?.last_error}
        <Badge text="Error" variant="danger" title={status.last_error} />
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void loadStatus()}>
        Refresh
      </button>
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={running}
        onclick={() => void triggerSweep()}
      >
        {running ? "Running Triage…" : "Run Triage Now"}
      </button>
    </div>
  </Card>

  {#if statusError}
    <AlertBanner variant="danger">{statusError}</AlertBanner>
  {:else if status?.last_error}
    <AlertBanner variant="danger">Last triage sweep error: {status.last_error}</AlertBanner>
  {/if}

  <SubTabs
    {tabs}
    active={parsed.tab}
    ariaLabel="Triage console sections"
    onSelect={(next) => navigateTab(next)}
  />

  {#if parsed.tab === "workstreams"}
    <TriageWorkstreamsSection
      {refreshNonce}
      onChanged={() => {
        void loadStatus();
        refreshNonce += 1;
      }}
    />
  {:else if parsed.tab === "digests"}
    <TriageDigestsTab
      selectedDigestId={parsed.digestId}
      {refreshNonce}
      onNavigate={doNavigate}
      onChanged={() => {
        void loadStatus();
        refreshNonce += 1;
      }}
    />
  {:else if parsed.tab === "policy"}
    <TriagePolicyTab {refreshNonce} onSaved={() => void loadStatus()} />
  {:else if parsed.tab === "intelligence"}
    <TriageIntelligenceTab
      {refreshNonce}
      onNavigate={doNavigate}
      onChanged={() => {
        void loadStatus();
        refreshNonce += 1;
      }}
    />
  {:else if parsed.tab === "decisions"}
    <TriageDecisionsTab {refreshNonce} onNavigate={doNavigate} />
  {:else}
    <TriageRulesTab {refreshNonce} onNavigate={doNavigate} />
  {/if}
</div>
