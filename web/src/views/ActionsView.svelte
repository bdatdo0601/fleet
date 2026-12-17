<script lang="ts">
  import ActionEditorModal from "../components/actions/ActionEditorModal.svelte";
  import ActionTestModal from "../components/actions/ActionTestModal.svelte";
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import Card from "../components/ui/Card.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import {
    type ActionSourceFilter,
    actionHasForm,
    type ComposerActionRecord,
    countActionsBySource,
    deleteCustomAction,
    fetchActionLibrary,
    filterComposerActions,
    setComposerActionEnabled,
  } from "../lib/chat/actionLibrary";
  import { readErrorMessage } from "../lib/decode";
  import { reconcileKeyedArray } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import { INPUT_CLS } from "../lib/uiClasses";

  interface Props {
    ctx?: Partial<NavContext>;
    subRoute?: string;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { ctx, subRoute = "", embedded = false }: Props = $props();

  let actions = $state<ComposerActionRecord[]>([]);
  let decisionModel = $state("");
  let extractionModel = $state("");
  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let query = $state("");
  let sourceFilter = $state<ActionSourceFilter>("all");
  let busyIds = $state<string[]>([]);

  $effect(() => {
    const sub = subRoute.trim();

    if (sub === "builtin" || sub === "plugin" || sub === "custom") {
      sourceFilter = sub;
    }
  });

  const counts = $derived(countActionsBySource(actions));
  const visibleActions = $derived(filterComposerActions(actions, sourceFilter, query));

  const filterItems = $derived([
    { id: "all" as const, label: "All", count: counts.all },
    { id: "builtin" as const, label: "Built-in", count: counts.builtin },
    { id: "plugin" as const, label: "Plugins", count: counts.plugin },
    { id: "custom" as const, label: "Custom", count: counts.custom },
  ]);

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  async function loadActions(signal: AbortSignal) {
    loading = !loadedOnce;
    loadError = "";

    try {
      const res = await fetchActionLibrary(signal);

      if (signal.aborted) {
        return;
      }

      actions = reconcileKeyedArray(actions, res.actions, (act) => act.id);
      decisionModel = res.decision_model;
      extractionModel = res.extraction_model;
      loadedOnce = true;
      loading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal.aborted) {
        return;
      }

      loadError = readErrorMessage(err, "Failed to load composer actions");
      loading = false;
    }
  }

  $effect(() => {
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _epoch;
    void _refresh;

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    void loadActions(ac.signal);

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  function openNewAction() {
    appStore.openModal("New Composer Action", ActionEditorModal, {
      existing: null,
      cloneSource: null,
      onSaved: doRefresh,
    });
  }

  function openEditAction(act: ComposerActionRecord) {
    appStore.openModal(`Edit Action: ${act.label}`, ActionEditorModal, {
      existing: act,
      cloneSource: null,
      onSaved: doRefresh,
    });
  }

  function openTestAction(act: ComposerActionRecord) {
    appStore.openModal(`Inspect & Test: ${act.label}`, ActionTestModal, {
      action: act,
      onClone: (sourceAct: ComposerActionRecord) => {
        appStore.openModal(`Clone Action: ${sourceAct.label}`, ActionEditorModal, {
          existing: null,
          cloneSource: sourceAct,
          onSaved: doRefresh,
        });
      },
    });
  }

  async function toggleEnabled(act: ComposerActionRecord) {
    if (busyIds.includes(act.id)) {
      return;
    }

    busyIds = [...busyIds, act.id];

    try {
      const updated = await setComposerActionEnabled(act.id, !act.enabled);
      actions = actions.map((item) => (item.id === updated.id ? updated : item));
      appStore.toast(`${updated.label} ${updated.enabled ? "enabled" : "disabled"}`, "ok");
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to update action"), "error");
    } finally {
      busyIds = busyIds.filter((id) => id !== act.id);
    }
  }

  async function removeAction(act: ComposerActionRecord) {
    if (busyIds.includes(act.id)) {
      return;
    }

    const confirmed = await appStore.confirmDialog(
      "Delete Action?",
      `Delete custom composer action "${act.id}"?`,
      "Delete",
      true
    );

    if (!confirmed) {
      return;
    }

    busyIds = [...busyIds, act.id];

    try {
      await deleteCustomAction(act.id);
      actions = actions.filter((item) => item.id !== act.id);
      appStore.toast(`Deleted action ${act.id}`, "ok");
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to delete action"), "error");
    } finally {
      busyIds = busyIds.filter((id) => id !== act.id);
    }
  }
</script>

{#snippet actionsBody()}
  <div class="flex flex-wrap items-center justify-between gap-2.5 mb-3.5 pb-2.5 border-b border-border-subtle">
    <div class="flex flex-wrap items-center gap-2 min-w-0">
      <FilterChips
        items={filterItems}
        active={sourceFilter}
        ariaLabel="Filter actions by source"
        onSelect={(next) => { sourceFilter = next; }}
      />
      {#if decisionModel || extractionModel}
        <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-text-soft">
          {#if decisionModel}
            <Badge text={`Stage 1: ${decisionModel}`} variant="neutral" />
          {/if}
          {#if extractionModel}
            <Badge text={`Stage 2: ${extractionModel}`} variant="info" />
          {/if}
        </div>
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-2 max-md:w-full">
      <input
        type="search"
        class={`${INPUT_CLS} min-w-[200px] max-md:flex-1`}
        aria-label="Filter actions"
        placeholder="Filter actions by id, trigger, or target…"
        bind:value={query}
      />
      {#if embedded}
        <button type="button" class="btn btn-sm btn-primary" onclick={openNewAction}>
          New Action
        </button>
      {/if}
    </div>
  </div>

  {#if loadError && !loadedOnce}
    <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
  {:else if loading && actions.length === 0}
    <EmptyState description="Loading composer actions…" />
  {:else if visibleActions.length === 0}
    <EmptyState
      description={actions.length === 0
        ? "No composer actions registered yet. Create one here or ask the assistant in #chat."
        : "No composer actions match the current filter."}
    />
  {:else}
    {#if loadError}
      <AlertBanner variant="danger" role="alert" className="mb-3">{loadError}</AlertBanner>
    {/if}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(300px,100%),1fr))] gap-3 min-w-0 [&>*]:min-w-0">
      {#each visibleActions as act (act.id)}
        {@const busy = busyIds.includes(act.id)}
        <Card as="article" className={act.enabled ? "" : "opacity-75"}>
          <div class="flex flex-wrap items-start justify-between gap-2 mb-2">
            <div class="min-w-0">
              <h3 class="m-0 text-[14px] font-semibold text-text leading-snug">{act.label}</h3>
              <code class="font-mono text-[11px] text-text-soft break-all">{act.id}</code>
            </div>

            <div class="flex flex-wrap items-center gap-1.5 shrink-0">
              <button
                type="button"
                class="btn btn-sm"
                aria-pressed={act.enabled ? "true" : "false"}
                disabled={busy}
                onclick={() => void toggleEnabled(act)}
              >
                {act.enabled ? "Disable" : "Enable"}
              </button>
              <button
                type="button"
                class="btn btn-sm"
                disabled={busy}
                onclick={() => openTestAction(act)}
              >
                Test
              </button>
              {#if act.source === "custom"}
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={busy}
                  onclick={() => openEditAction(act)}
                >
                  Edit
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  disabled={busy}
                  onclick={() => void removeAction(act)}
                >
                  Delete
                </button>
              {/if}
            </div>
          </div>

          {#if act.description}
            <p class="m-0 mb-1.5 text-[12.5px] text-text-soft">{act.description}</p>
          {/if}
          <div class="text-[12px] text-text-muted mb-2">
            <span class="font-semibold text-text-soft">Trigger:</span> {act.trigger}
          </div>

          {#if act.examples && act.examples.length > 0}
            <div class="flex flex-wrap items-center gap-1 mb-2.5">
              {#each act.examples.slice(0, 3) as sample (sample)}
                <span class="inline-block rounded-md border border-border-subtle bg-surface-alt px-1.5 py-0.5 text-[11px] text-text-muted">
                  "{sample}"
                </span>
              {/each}
            </div>
          {/if}

          <div class="flex flex-wrap items-center gap-1.5">
            {#if act.source === "builtin"}
              <Badge text="builtin" variant="neutral" />
            {:else if act.source === "plugin"}
              <Badge text={`plugin:${act.plugin_name || "unknown"}`} variant="info" />
            {:else}
              <Badge text="custom" variant="ok" />
            {/if}
            <Badge text={`${act.target_kind}:${act.target_ref}`} variant="neutral" />
            <Badge
              text={act.execution_policy}
              variant={act.execution_policy === "auto" ? "ok" : "info"}
            />
            {#if actionHasForm(act)}
              <Badge text="A2UI form" variant="info" />
            {/if}
            {#if !act.enabled}
              <Badge text="Disabled" variant="warn" />
            {/if}
          </div>
        </Card>
      {/each}
    </div>
  {/if}
{/snippet}

{#if embedded}
  {@render actionsBody()}
{:else}
  <Section
    title="Action Library"
    subtitle="Live composer intents matched by Jev, extracted via Clairic, and rendered with A2UI"
  >
    {#snippet actions()}
      <button type="button" class="btn btn-sm btn-primary" onclick={openNewAction}>
        New Action
      </button>
    {/snippet}
    {@render actionsBody()}
  </Section>
{/if}
