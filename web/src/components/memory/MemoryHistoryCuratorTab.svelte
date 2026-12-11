<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import {
    type CuratorReport,
    type CuratorStatus,
    curatorStateBadge,
    type MemoryRevision,
  } from "../../lib/memory";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    ALERT_DANGER_CLS,
    CARD_CLS,
    CARD_GRID_CLS,
    CODE_PRE_CLS,
    EMPTY_BOX_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import Section from "../Section.svelte";
  import { openMemoryDetailModal } from "./MemoryDetailModal.svelte";

  interface Props {
    tab: "history" | "curator";
    revisions: MemoryRevision[];
    historyLoading: boolean;
    historyError: string;
    curatorStatus: CuratorStatus | null;
    curatorLoading: boolean;
    curatorError: string;
    curatorReports: CuratorReport[] | null;
    onRefresh: () => Promise<void>;
    onReloadCurator: () => Promise<void>;
    onReportsChange: (reports: CuratorReport[]) => void;
  }

  let {
    tab,
    revisions,
    historyLoading,
    historyError,
    curatorStatus,
    curatorLoading,
    curatorError,
    curatorReports,
    onRefresh,
    onReloadCurator,
    onReportsChange,
  }: Props = $props();

  let runLimit = $state(20);
  let runDry = $state(false);
  let runIncludeAll = $state(false);
  let runningCurator = $state(false);

  let cfgProvider = $state("openrouter");
  let cfgModel = $state("");
  let cfgBaseUrl = $state("");
  let cfgApiKey = $state("");
  let cfgReviewGlobal = $state(false);
  let cfgDataColl = $state("deny");
  let cfgZdr = $state(false);
  let cfgKeepAlive = $state("");
  let cfgNumCtx = $state("");
  let cfgTest = $state(true);
  let savingCfg = $state(false);
  let lastSyncedConfigSig = "";

  function curatorConfigSignature(st: CuratorStatus) {
    return JSON.stringify({
      provider: st.provider || "openrouter",
      model: st.model || "",
      base_url: st.base_url || "",
      review_global: Boolean(st.review_global),
      data_collection: st.data_collection || "deny",
      zdr: Boolean(st.zdr),
      keep_alive: st.keep_alive || "",
      num_ctx: st.num_ctx || 0,
      api_key_hint: st.api_key_hint || "",
    });
  }

  $effect(() => {
    const st = curatorStatus;

    if (!st) {
      return;
    }

    const sig = curatorConfigSignature(st);

    if (sig === lastSyncedConfigSig) {
      return;
    }

    lastSyncedConfigSig = sig;
    untrack(() => {
      cfgProvider = st.provider || "openrouter";
      cfgModel = st.model || "";
      cfgBaseUrl = st.base_url || "";
      cfgApiKey = "";
      cfgReviewGlobal = Boolean(st.review_global);
      cfgDataColl = st.data_collection || "deny";
      cfgZdr = Boolean(st.zdr);
      cfgKeepAlive = st.keep_alive || "";
      cfgNumCtx = st.num_ctx ? String(st.num_ctx) : "";
      cfgTest = true;
    });
  });

  async function revertFromHistory(r: MemoryRevision) {
    const ok = await appStore.confirmDialog(
      "Revert Memory?",
      `Restore ${r.scope}/${r.key} to r${r.revision}?`,
      "Revert",
      false,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/memory/revert", { scope: r.scope, key: r.key, revision: r.revision });
      appStore.toast(`Reverted ${r.scope}/${r.key} -> r${r.revision}`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to revert memory", "error");
    }
  }

  async function handleRunCurator() {
    runningCurator = true;

    try {
      const res = await api<{ reports?: CuratorReport[] }>("POST", "/v1/memory/curator/run", {
        limit: Number.parseInt(String(runLimit), 10) || 20,
        dry_run: runDry,
        include_all: runIncludeAll,
      });

      const nextReports = res.reports || [];
      onReportsChange(nextReports);
      appStore.toast(`Curator ran on ${nextReports.length} item(s)`, "ok");
      await onReloadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Curator run failed", "error");
    } finally {
      runningCurator = false;
    }
  }

  async function handleSaveCurator(ev: SubmitEvent) {
    ev.preventDefault();
    appStore.editing = true;
    const apiKey = cfgApiKey;
    cfgApiKey = "";
    savingCfg = true;

    try {
      await api("POST", "/v1/memory/curator", {
        enabled: true,
        provider: cfgProvider,
        model: cfgModel.trim(),
        base_url: cfgBaseUrl.trim(),
        api_key: apiKey,
        review_global: cfgReviewGlobal,
        data_collection: cfgDataColl,
        zdr: cfgZdr,
        keep_alive: cfgKeepAlive.trim(),
        num_ctx: Number.parseInt(cfgNumCtx, 10) || 0,
        test: cfgTest,
      });
      appStore.toast("Curator saved and enabled", "ok");
      appStore.editing = false;
      await onReloadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save curator configuration", "error");
    } finally {
      savingCfg = false;
      appStore.editing = false;
    }
  }

  async function handleDisableCurator() {
    try {
      await api("POST", "/v1/memory/curator", { disable: true });
      appStore.toast("Curator disabled", "ok");
      await onReloadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to disable curator", "error");
    }
  }

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const checkboxCls = "w-[17px] h-[17px] flex-none accent-accent cursor-pointer";

  const formRow2Cls =
    "grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0";
</script>

{#if tab === "history"}
  {#if historyError && revisions.length === 0}
    <div class={ALERT_DANGER_CLS} role="alert">{historyError}</div>
  {:else if historyLoading && revisions.length === 0}
    <div class={EMPTY_BOX_CLS}>Loading audit history…</div>
  {:else if revisions.length === 0}
    <Section title="Audit History">
      <div class={EMPTY_BOX_CLS}>No memory revisions recorded yet.</div>
    </Section>
  {:else}
    <Section title="Audit History">
      {#if historyError}
        <div class={`${ALERT_DANGER_CLS} mb-3`} role="alert">{historyError}</div>
      {/if}
      <div class="grid gap-3 min-w-0">
        {#each revisions as r (`${r.scope}/${r.key}:${r.revision}`)}
          <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
            <summary class="cursor-pointer font-semibold text-[13px] text-text flex flex-wrap items-center gap-1.5">
              <span class="font-mono text-xs">{`${r.scope}/${r.key} r${r.revision}`}</span>
              {" "}
              <Badge text={r.status} variant={r.status === "active" ? "ok" : "warn"} />
              {" "}
              <span class="text-xs text-text-soft">
                {`${r.source} · ${r.device || "-"} · ${relTime(r.created_at)} · ${r.reason}`}
              </span>
            </summary>
            <div class="mt-2 grid gap-3 min-w-0">
              <div class="text-xs text-text-soft">{r.summary}</div>
              <pre class={CODE_PRE_CLS}>{r.body}</pre>
              <div class="flex flex-wrap items-center justify-end gap-1.5">
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => void openMemoryDetailModal(r.scope, r.key, onRefresh)}
                >
                  Inspect Current
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => void revertFromHistory(r)}
                >
                  {`Revert to r${r.revision}`}
                </button>
              </div>
            </div>
          </details>
        {/each}
      </div>
    </Section>
  {/if}
{:else if curatorLoading && !curatorStatus}
  <div class={EMPTY_BOX_CLS}>Loading curator status…</div>
{:else if curatorError && !curatorStatus}
  <div class={ALERT_DANGER_CLS} role="alert">{curatorError}</div>
{:else if curatorStatus}
  {@const curBadge = curatorStateBadge(curatorStatus)}
  {#if curatorError}
    <div class={`${ALERT_DANGER_CLS} mb-3`} role="alert">{curatorError}</div>
  {/if}
  {#if !appStore.isAdmin}
    <Section title="Curator">
      <article class={CARD_CLS}>
        <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">Status &amp; Manual Run</h3>
          <Badge text={curBadge.label} variant={curBadge.variant} />
        </div>
        <div class="text-xs text-text-soft mb-2">
          {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
        </div>
        {#if curatorStatus.last_error}
          <div class={`${ALERT_DANGER_CLS} mb-2`}>{`Last error: ${curatorStatus.last_error}`}</div>
        {/if}
        <div class="text-xs text-text-soft">
          {`${curatorStatus.provider || "-"} · ${curatorStatus.model || "-"} · ${curatorStatus.review_global ? "Review queue (opt-in)" : "Auto-apply (opt-out)"} — Only admin devices can configure or manually trigger the curator.`}
        </div>
      </article>
    </Section>
  {:else}
    <Section title="Curator Runtime">
      <article class={CARD_CLS}>
        <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">Status &amp; Manual Run</h3>
          <Badge text={curBadge.label} variant={curBadge.variant} />
        </div>
        <div class="text-xs text-text-soft mb-2">
          {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
        </div>
        {#if curatorStatus.last_error}
          <div class={`${ALERT_DANGER_CLS} mb-2`}>{`Last error: ${curatorStatus.last_error}`}</div>
        {/if}

        <div class="flex flex-wrap items-center gap-2 m-0">
          <Field label="Batch Limit">
            {#snippet children(controlId)}
              <input
                id={controlId}
                type="number"
                min={1}
                max={200}
                class="max-w-[150px] max-md:max-w-none"
                bind:value={runLimit}
              />
            {/snippet}
          </Field>
          <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
            <input type="checkbox" class={checkboxCls} bind:checked={runDry} />
            Dry run
          </label>
          <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
            <input type="checkbox" class={checkboxCls} bind:checked={runIncludeAll} />
            Include all active
          </label>
          <button
            type="button"
            class="btn btn-primary"
            disabled={runningCurator}
            onclick={() => void handleRunCurator()}
          >
            Run Curator Now
          </button>
        </div>

        {#if curatorReports !== null}
          <div class="mt-2">
            {#if curatorReports.length === 0}
              <div class="text-text-soft text-xs">No pending curation jobs processed.</div>
            {:else}
              <div class={TABLE_WRAP_CLS}>
                <table class={TABLE_CLS}>
                  <thead class={THEAD_CLS}>
                    <tr>
                      <th class={TABLE_TH_CLS}>Memory</th>
                      <th class={TABLE_TH_CLS}>Action</th>
                      <th class={TABLE_TH_CLS}>Target</th>
                      <th class={TABLE_TH_CLS}>Applied</th>
                      <th class={TABLE_TH_CLS}>Reason / Error</th>
                    </tr>
                  </thead>
                  <tbody class={TBODY_CLS}>
                    {#each curatorReports as r, idx (`${idx}:${r.memory_scope}/${r.memory_key}`)}
                      <tr class={TABLE_TR_CLS}>
                        <td data-label="Memory" class={`${tdPrimaryCls} font-mono text-xs`}>
                          {`${r.memory_scope}/${r.memory_key}`}
                        </td>
                        <td data-label="Action" class={TABLE_TD_CLS}>
                          <Badge
                            text={r.action}
                            variant={r.error ? "danger" : r.applied ? "ok" : "info"}
                          />
                        </td>
                        <td data-label="Target" class={`${TABLE_TD_CLS} font-mono text-xs`}>
                          {r.target_key ? `${r.target_scope || r.memory_scope}/${r.target_key}` : "-"}
                        </td>
                        <td data-label="Applied" class={TABLE_TD_CLS}>
                          {r.applied ? "yes" : r.queued_proposal_id ? `#${r.queued_proposal_id}` : "no"}
                        </td>
                        <td data-label="Reason / Error" class={`${TABLE_TD_CLS} text-xs`}>{r.error || r.reason || "-"}</td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
          </div>
        {/if}
      </article>
    </Section>

    <Section title="Curator Configuration">
      <form class={CARD_GRID_CLS} onsubmit={handleSaveCurator}>
        <div class={formRow2Cls}>
          <Field label="Provider">
            {#snippet children(controlId)}
              <select id={controlId} bind:value={cfgProvider}>
                {#each ["openrouter", "openai", "ollama", "custom"] as p (p)}
                  <option value={p}>{p}</option>
                {/each}
              </select>
            {/snippet}
          </Field>
          <Field label="Model">
            {#snippet children(controlId)}
              <input id={controlId} type="text" bind:value={cfgModel} />
            {/snippet}
          </Field>
        </div>

        <div class={formRow2Cls}>
          <Field label="Base URL">
            {#snippet children(controlId)}
              <input id={controlId} type="text" bind:value={cfgBaseUrl} />
            {/snippet}
          </Field>
          <Field label="API Key">
            {#snippet children(controlId)}
              <input
                id={controlId}
                type="password"
                autocomplete="off"
                placeholder={curatorStatus?.api_key_hint
                  ? `Leave blank to keep ${curatorStatus.api_key_hint}`
                  : "API key (optional for Ollama)"}
                bind:value={cfgApiKey}
              />
            {/snippet}
          </Field>
        </div>

        <div class={formRow2Cls}>
          <Field label="OpenRouter Data Collection">
            {#snippet children(controlId)}
              <select id={controlId} bind:value={cfgDataColl}>
                <option value="deny">deny</option>
                <option value="allow">allow</option>
              </select>
            {/snippet}
          </Field>
          <Field label="Ollama Keep Alive">
            {#snippet children(controlId)}
              <input id={controlId} type="text" placeholder="e.g. 2m" bind:value={cfgKeepAlive} />
            {/snippet}
          </Field>
        </div>

        <Field label="Ollama Num Ctx">
          {#snippet children(controlId)}
            <input id={controlId} type="number" placeholder="e.g. 8192" bind:value={cfgNumCtx} />
          {/snippet}
        </Field>

        <div class="flex flex-wrap items-center gap-1.5">
          <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
            <input type="checkbox" class={checkboxCls} bind:checked={cfgReviewGlobal} />
            Stage global promotions for manual review
          </label>
          <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
            <input type="checkbox" class={checkboxCls} bind:checked={cfgZdr} />
            OpenRouter ZDR
          </label>
          <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
            <input type="checkbox" class={checkboxCls} bind:checked={cfgTest} />
            Test connection before saving
          </label>
        </div>

        <div class="flex flex-wrap items-center justify-between gap-1.5">
          <button
            type="button"
            class="btn btn-danger"
            disabled={!curatorStatus.enabled}
            onclick={() => void handleDisableCurator()}
          >
            Disable Curator
          </button>
          <button type="submit" class="btn btn-primary" disabled={savingCfg}>
            Save &amp; Enable Curator
          </button>
        </div>
      </form>
    </Section>
  {/if}
{/if}
