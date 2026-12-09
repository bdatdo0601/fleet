<script module lang="ts">
  import { appStore } from "../../lib/stores/app.svelte";
  import ChatPermissionsModalSelf from "./ChatPermissionsModal.svelte";

  export function openAssistantPermissionsModal(onChanged?: () => void) {
    appStore.openModal(
      'Permissions & Event Trust',
      ChatPermissionsModalSelf,
      {
        onChanged,
        onClose: () => appStore.closeModal(),
      },
      { wide: true }
    );
  }
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    countObservedTrust,
    type DomainGrantRecord,
    type EventTrustRule,
    type EventTrustSuggestion,
    filterObservedEvents,
    isObservedEventTrusted,
    type ObservedFilterMode,
    type PermissionsData,
    type PermissionsHandlers,
    type PermissionsTabId,
    removeAppliedSuggestions,
    suggestionTrust,
    toTrustRulePayload,
  } from '../../lib/chat/permissions';
  import { readErrorMessage } from '../../lib/decode';
  import Badge from '../Badge.svelte';
  import Field from "../Field.svelte";

  interface Props {
    data?: PermissionsData | null;
    handlers?: PermissionsHandlers;
    initialTab?: PermissionsTabId;
    onChanged?: () => void;
    onClose?: () => void;
  }

  let {
    data: dataProp = undefined,
    handlers: handlersProp = undefined,
    initialTab = "events",
    onChanged = undefined,
    onClose = undefined,
  }: Props = $props();

  let loadedData = $state<PermissionsData | null>(null);
  let loading = $state(false);
  let loadError = $state("");

  let activeTab = $state<PermissionsTabId>("events");
  let filterMode = $state<ObservedFilterMode>("all");
  let searchQuery = $state("");
  let suggestions = $state<EventTrustSuggestion[] | null>(null);
  let scanning = $state(false);
  let applyingAll = $state(false);
  let applyingTrusted = $state(false);

  $effect(() => {
    if (initialTab === "events" || initialTab === "acls" || initialTab === "boundary") {
      activeTab = initialTab;
    }
  });

  let ruleSrc = $state('');
  let ruleType = $state('');
  let ruleActor = $state('');
  let ruleTrust = $state('trusted');
  let ruleNote = $state('');

  let aclPath = $state('');
  let aclMode = $state('read_only');
  let aclReason = $state('');

  const activeData = $derived(dataProp !== undefined ? dataProp : loadedData);
  const untrustedAllow = $derived(Boolean(activeData?.untrusted_allow_network));
  const rules = $derived(Array.isArray(activeData?.owner_policy?.event_trust) ? activeData.owner_policy.event_trust : []);
  const observed = $derived(Array.isArray(activeData?.observed_events) ? activeData.observed_events : []);
  const pathStatuses = $derived(Array.isArray(activeData?.path_statuses) ? activeData.path_statuses : []);
  const activeGrants = $derived(Array.isArray(activeData?.active_grants) ? activeData.active_grants : []);
  const assistantUser = $derived(activeData?.assistant_user || "fleet-assistant");

  const counts = $derived(countObservedTrust(observed));
  const filteredObserved = $derived(filterObservedEvents(observed, filterMode, searchQuery));

  const trustedSuggestions = $derived(
    Array.isArray(suggestions) ? suggestions.filter((s) => suggestionTrust(s) === "trusted") : [],
  );

  async function reload() {
    if (dataProp !== undefined) {
      return;
    }

    loading = loadedData === null;
    loadError = '';

    try {
      loadedData = await api<PermissionsData>('GET', '/v1/assistant/permissions');
    } catch (err) {
      loadError = readErrorMessage(err, 'Failed loading permissions');
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    if (dataProp === undefined) {
      void reload();
    }
  });

  function notifyChanged() {
    onChanged?.();
  }

  function handleError(err: Error, fallback = 'Action failed') {
    if (handlersProp?.onError) {
      handlersProp.onError(err);

      return;
    }

    appStore.toast(err.message || fallback, 'error');
  }

  async function toggleUntrustedNetwork(allow: boolean) {
    if (handlersProp?.onToggleUntrustedNetwork) {
      await handlersProp.onToggleUntrustedNetwork(allow);

      return;
    }

    try {
      await api("PUT", "/v1/assistant/permissions/untrusted-network", { allow });
      appStore.toast(`Untrusted event network ${allow ? "enabled" : "disabled"}`, "ok");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  async function scanAndSuggest() {
    scanning = true;

    try {
      const res = handlersProp?.onSuggestEventTrust
        ? await handlersProp.onSuggestEventTrust()
        : await api<{ suggestions?: EventTrustSuggestion[] }>(
            "POST",
            "/v1/assistant/permissions/event-trust/suggest",
            {},
          );

      suggestions = Array.isArray(res?.suggestions) ? res.suggestions : [];
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    } finally {
      scanning = false;
    }
  }

  async function upsertRule(rule: Required<EventTrustRule>) {
    if (handlersProp?.onUpsertEventTrust) {
      await handlersProp.onUpsertEventTrust(rule);

      return;
    }

    try {
      await api("PUT", "/v1/assistant/permissions/event-trust", rule);
      appStore.toast("Event trust rule saved", "ok");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  async function applySuggestionList(items: EventTrustSuggestion[]) {
    if (!items || items.length === 0) {
      return;
    }

    const payloads = items.map((s) => toTrustRulePayload(s, "jev suggestion"));
    suggestions = removeAppliedSuggestions(suggestions, items);

    if (handlersProp?.onApplyEventTrustBatch) {
      await handlersProp.onApplyEventTrustBatch(payloads);

      return;
    }

    if (handlersProp?.onUpsertEventTrust) {
      for (const p of payloads) {
        await handlersProp.onUpsertEventTrust(p);
      }

      return;
    }

    try {
      for (const rule of payloads) {
        await api("PUT", "/v1/assistant/permissions/event-trust", rule);
      }

      appStore.toast(`Applied ${payloads.length} event trust rule${payloads.length === 1 ? "" : "s"}`, "ok");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
      await reload();
    }
  }

  async function applyAllSuggestions() {
    if (!Array.isArray(suggestions) || suggestions.length === 0) {
      return;
    }

    applyingAll = true;

    try {
      await applySuggestionList(suggestions);
    } finally {
      applyingAll = false;
    }
  }

  async function applyTrustedSuggestions() {
    if (trustedSuggestions.length === 0) {
      return;
    }

    applyingTrusted = true;

    try {
      await applySuggestionList(trustedSuggestions);
    } finally {
      applyingTrusted = false;
    }
  }

  async function deleteRule(rule: EventTrustRule) {
    if (handlersProp?.onDeleteEventTrust) {
      await handlersProp.onDeleteEventTrust(rule);

      return;
    }

    try {
      const q = new URLSearchParams({
        source: rule.source || "",
        type: rule.type || "",
        actor: rule.actor || "",
      });

      await api("DELETE", `/v1/assistant/permissions/event-trust?${q.toString()}`);
      appStore.toast("Event trust rule removed", "info");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  async function grantPathACL() {
    const req = {
      path: aclPath.trim(),
      mode: aclMode,
      reason: aclReason.trim(),
    };

    if (handlersProp?.onGrantPathACL) {
      await handlersProp.onGrantPathACL(req);

      return;
    }

    try {
      await api("POST", "/v1/assistant/permissions/paths", req);
      appStore.toast("Host path POSIX ACL granted", "ok");
      aclPath = "";
      aclReason = "";
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  async function revokePathACL(path: string) {
    if (handlersProp?.onRevokePathACL) {
      await handlersProp.onRevokePathACL(path);

      return;
    }

    try {
      await api("DELETE", `/v1/assistant/permissions/paths?path=${encodeURIComponent(path)}`);
      appStore.toast("Host path POSIX ACL revoked", "info");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  async function revokeGrant(g: DomainGrantRecord) {
    if (handlersProp?.onRevokeGrant) {
      await handlersProp.onRevokeGrant(g);

      return;
    }

    try {
      const q = new URLSearchParams({
        channel: g.channel_id || "",
        topic_id: g.topic_id || "",
        domain: g.domain || "",
      });

      await api("DELETE", `/v1/assistant/permissions/grants?${q.toString()}`);
      appStore.toast("Domain grant revoked", "info");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, 'Action failed')));
    }
  }

  function handleClose() {
    if (handlersProp?.onClose) {
      handlersProp.onClose();
    } else if (onClose) {
      onClose();
    } else {
      appStore.closeModal();
    }
  }
</script>

<div class="flex flex-col flex-auto min-h-0">
  {#if loading}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      Loading permissions…
    </div>
  {:else if loadError}
    <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-danger-bg text-danger-text"
      >
        {loadError}
      </div>
    </div>
  {:else if activeData}
    <div class="flex flex-auto min-h-0 overflow-hidden max-md:flex-col">
      <nav
        class="flex-[0_0_185px] max-md:flex-none flex flex-col max-md:flex-row max-md:flex-nowrap max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden gap-1 p-3 max-md:px-2.5 max-md:py-2 border-r max-md:border-r-0 max-md:border-b border-border-subtle max-md:border-border bg-surface-alt overflow-y-auto"
        aria-label="Permissions sections"
      >
        <button
          type="button"
          class={`flex items-center justify-between w-full max-md:w-auto max-md:flex-none max-md:whitespace-nowrap text-left px-[11px] py-2 max-md:px-2.5 max-md:py-1.5 rounded-[8px] border font-[inherit] text-[13px] cursor-pointer transition-[background-color,color,border-color] duration-150 ${activeTab === "events" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_28%,transparent)] text-accent-text font-semibold" : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface hover:text-text"}`}
          onclick={() => (activeTab = "events")}
        >
          <span>Event Trust</span>
          <span class="badge badge-neutral">{observed.length}</span>
        </button>
        <button
          type="button"
          class={`flex items-center justify-between w-full max-md:w-auto max-md:flex-none max-md:whitespace-nowrap text-left px-[11px] py-2 max-md:px-2.5 max-md:py-1.5 rounded-[8px] border font-[inherit] text-[13px] cursor-pointer transition-[background-color,color,border-color] duration-150 ${activeTab === "acls" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_28%,transparent)] text-accent-text font-semibold" : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface hover:text-text"}`}
          onclick={() => (activeTab = "acls")}
        >
          <span>Host ACLs</span>
          <span class="badge badge-neutral">{pathStatuses.length}</span>
        </button>
        <button
          type="button"
          class={`flex items-center justify-between w-full max-md:w-auto max-md:flex-none max-md:whitespace-nowrap text-left px-[11px] py-2 max-md:px-2.5 max-md:py-1.5 rounded-[8px] border font-[inherit] text-[13px] cursor-pointer transition-[background-color,color,border-color] duration-150 ${activeTab === "boundary" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_28%,transparent)] text-accent-text font-semibold" : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface hover:text-text"}`}
          onclick={() => (activeTab = "boundary")}
        >
          <span>Boundary &amp; Grants</span>
          <span class="badge badge-neutral">{activeGrants.length}</span>
        </button>
      </nav>

      <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
        <!-- Tab 1: Event Trust -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "events" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0 flex items-center justify-between gap-3 flex-wrap"
          >
            <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
              <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                <h4 class="m-0 text-[14px] font-semibold text-text">Event Trust Scanner</h4>
                <Badge text={assistantUser} variant="info" />
              </div>
              <div class="mt-[3px] text-xs text-text-soft">
                {counts.trustedCount} trusted · {counts.untrustedCount} untrusted · {rules.length} rule(s)
              </div>
            </div>
            <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={scanning}
                onclick={() => void scanAndSuggest()}
              >
                {scanning ? "Scanning…" : "Scan & Suggest (jev)"}
              </button>
            </div>
          </section>

          {#if Array.isArray(suggestions)}
            {#if suggestions.length === 0}
              <div
                class="border border-[color-mix(in_srgb,var(--accent)_32%,var(--border-subtle))] bg-[color-mix(in_srgb,var(--accent-soft)_45%,var(--surface))] rounded-[12px] px-3.5 py-3 flex flex-col gap-2.5"
              >
                <div class="flex items-center justify-between gap-2.5 flex-wrap">
                  <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                    <strong>Jev Scan Complete</strong>
                    <Badge text="0 new" variant="neutral" />
                  </div>
                  <button type="button" class="btn btn-sm" onclick={() => (suggestions = null)}>
                    Dismiss
                  </button>
                </div>
                <div class="px-3 py-3.5 text-center text-xs text-text-soft">
                  No new event-trust rule suggestions for your unconfigured categories.
                </div>
              </div>
            {:else}
              <section
                class="border border-[color-mix(in_srgb,var(--accent)_32%,var(--border-subtle))] bg-[color-mix(in_srgb,var(--accent-soft)_45%,var(--surface))] rounded-[12px] px-3.5 py-3 flex flex-col gap-2.5"
              >
                <div class="flex items-center justify-between gap-2.5 flex-wrap">
                  <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                    <strong>Jev Rule Suggestions</strong>
                    <Badge text={`${suggestions.length} ready`} variant="info" />
                  </div>
                  <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                    {#if trustedSuggestions.length > 0 && trustedSuggestions.length < suggestions.length}
                      <button
                        type="button"
                        class="btn btn-sm"
                        disabled={applyingTrusted}
                        onclick={() => void applyTrustedSuggestions()}
                      >
                        Apply Trusted ({trustedSuggestions.length})
                      </button>
                    {/if}
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      disabled={applyingAll}
                      onclick={() => void applyAllSuggestions()}
                    >
                      {applyingAll ? "Applying…" : `Apply All (${suggestions.length})`}
                    </button>
                    <button type="button" class="btn btn-sm" onclick={() => (suggestions = null)}>
                      Dismiss
                    </button>
                  </div>
                </div>
                <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
                  {#each suggestions as s}
                    {@const trustVal = suggestionTrust(s)}
                    {@const conf =
                      typeof s.confidence === "number" && s.confidence > 0
                        ? `${Math.round(s.confidence * 100)}% confidence`
                        : ""}
                    {@const meta = [s.reason || "", conf].filter(Boolean).join(" · ")}
                    <div
                      class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
                    >
                      <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                        <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                          <span class="font-mono text-xs">{s.source || "*"} / {s.type || "*"}</span>
                          {#if s.actor}
                            <Badge text={`actor: ${s.actor}`} variant="neutral" />
                          {/if}
                        </div>
                        {#if meta}
                          <div class="leading-[1.4] break-words text-xs text-text-soft">{meta}</div>
                        {/if}
                      </div>
                      <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                        <Badge text={trustVal} variant={trustVal === "trusted" ? "ok" : "warn"} />
                        <button
                          type="button"
                          class="btn btn-sm"
                          onclick={() => void applySuggestionList([s])}
                        >
                          Apply
                        </button>
                      </div>
                    </div>
                  {/each}
                </div>
              </section>
            {/if}
          {/if}

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
          >
            <div class="flex items-center justify-between gap-2.5">
              <h4 class="m-0 text-[14px] font-semibold text-text">Observed Event Categories</h4>
              <Badge text={String(observed.length)} variant="neutral" />
            </div>
            <div class="flex items-center justify-between gap-2 flex-wrap">
              <div
                class="inline-flex items-center gap-0.5 p-[3px] rounded-[8px] bg-surface-alt border border-border-subtle"
              >
                <button
                  type="button"
                  class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "all" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
                  onclick={() => (filterMode = "all")}
                >
                  All ({observed.length})
                </button>
                <button
                  type="button"
                  class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "untrusted" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
                  onclick={() => (filterMode = "untrusted")}
                >
                  Untrusted ({counts.untrustedCount})
                </button>
                <button
                  type="button"
                  class={`border-0 font-[inherit] text-xs px-[9px] py-1 rounded-[6px] cursor-pointer ${filterMode === "trusted" ? "bg-surface text-text shadow-card font-semibold" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
                  onclick={() => (filterMode = "trusted")}
                >
                  Trusted ({counts.trustedCount})
                </button>
              </div>
              <input
                type="search"
                class="flex-[1_1_180px] max-w-[260px] min-w-[140px] max-md:max-w-none max-md:w-full"
                placeholder="Filter source, type, or actor…"
                aria-label="Filter observed event categories"
                bind:value={searchQuery}
              />
            </div>
            <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
              {#if filteredObserved.length === 0}
                <div class="px-3 py-3.5 text-center text-xs text-text-soft">
                  {observed.length === 0
                    ? "No events recorded in events.db yet."
                    : "No observed event categories match this filter."}
                </div>
              {:else}
                {#each filteredObserved as ev}
                  {@const isTrusted = isObservedEventTrusted(ev)}
                  {@const subParts = [
                    ev.sample_title ? `“${ev.sample_title}”` : "",
                    ev.rule_source ? `matched: ${ev.rule_source}` : "",
                  ].filter(Boolean)}
                  <div
                    class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
                  >
                    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                        <span class="font-mono text-xs">{ev.source || "?"} · {ev.type || "?"}</span>
                        {#if ev.sample_actor}
                          <Badge text={`actor: ${ev.sample_actor}`} variant="neutral" />
                        {/if}
                      </div>
                      {#if subParts.length > 0}
                        <div class="leading-[1.4] break-words text-xs text-text-soft">
                          {subParts.join(" · ")}
                        </div>
                      {/if}
                    </div>
                    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                      <span
                        class="text-[11.5px] text-text-muted tabular-nums px-1.5 py-0.5 rounded-full bg-surface-alt"
                      >
                        {ev.count || 0}×
                      </span>
                      <Badge text={isTrusted ? "trusted" : "untrusted"} variant={isTrusted ? "ok" : "warn"} />
                      <button
                        type="button"
                        class="btn btn-sm"
                        onclick={() =>
                          void upsertRule({
                            source: ev.source || "",
                            type: ev.type || "",
                            actor: ev.sample_actor || "",
                            trust: isTrusted ? "untrusted" : "trusted",
                            note: "web permissions toggle",
                          })}
                      >
                        {isTrusted ? "Mark Untrusted" : "Mark Trusted"}
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
          >
            <div class="flex items-center justify-between gap-2.5">
              <h4 class="m-0 text-[14px] font-semibold text-text">Configured Trust Rules</h4>
              <Badge text={String(rules.length)} variant="neutral" />
            </div>
            <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
              {#if rules.length === 0}
                <div class="px-3 py-3.5 text-center text-xs text-text-soft">
                  No custom event trust rules configured.
                </div>
              {:else}
                {#each rules as r}
                  <div
                    class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
                  >
                    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                        <span class="font-mono text-xs">{r.source || "*"} / {r.type || "*"}</span>
                        {#if r.actor}
                          <Badge text={`actor: ${r.actor}`} variant="neutral" />
                        {/if}
                      </div>
                      {#if r.note}
                        <div class="leading-[1.4] break-words text-xs text-text-soft">{r.note}</div>
                      {/if}
                    </div>
                    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                      <Badge
                        text={r.trust || "untrusted"}
                        variant={r.trust === "trusted" ? "ok" : "warn"}
                      />
                      <button
                        type="button"
                        class="btn btn-sm btn-danger"
                        onclick={() => void deleteRule(r)}
                      >
                        Delete
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>

            <details class="pt-1">
              <summary class="cursor-pointer text-[13px] font-semibold text-accent-text py-1">
                + Add Custom Event Trust Rule
              </summary>
              <div class="flex flex-col gap-1.5 min-w-0 mt-2">
                <div
                  class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
                >
                  <Field label="Source">
                    {#snippet children(id)}
                      <input {id} type="text" placeholder="source (e.g. slacker)" bind:value={ruleSrc} />
                    {/snippet}
                  </Field>
                  <Field label="Event Type">
                    {#snippet children(id)}
                      <input {id} type="text" placeholder="type (e.g. slack.message or *)" bind:value={ruleType} />
                    {/snippet}
                  </Field>
                  <Field label="Actor (optional)">
                    {#snippet children(id)}
                      <input {id} type="text" placeholder="actor (optional)" bind:value={ruleActor} />
                    {/snippet}
                  </Field>
                  <Field label="Trust">
                    {#snippet children(id)}
                      <select {id} bind:value={ruleTrust}>
                        <option value="trusted">trusted</option>
                        <option value="untrusted">untrusted</option>
                      </select>
                    {/snippet}
                  </Field>
                </div>
                <Field label="Note">
                  {#snippet children(id)}
                    <input {id} type="text" placeholder="note (optional)" bind:value={ruleNote} />
                  {/snippet}
                </Field>
                <div class="flex flex-wrap items-center gap-1.5">
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    onclick={() =>
                      void upsertRule({
                        source: ruleSrc.trim(),
                        type: ruleType.trim() || "*",
                        actor: ruleActor.trim(),
                        trust: ruleTrust,
                        note: ruleNote.trim(),
                      })}
                  >
                    Add / Update Rule
                  </button>
                </div>
              </div>
            </details>
          </section>
        </div>

        <!-- Tab 2: Host ACLs -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "acls" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
          >
            <div class="flex items-center justify-between gap-2.5">
              <h4 class="m-0 text-[14px] font-semibold text-text">Granted Host Directories</h4>
              <Badge text={String(pathStatuses.length)} variant="neutral" />
            </div>
            <div class="text-xs text-text-soft">
              Only explicit paths below (excluding secrets such as ~/.ssh, ~/.fleet, Keychains) are readable by {assistantUser}.
            </div>
            <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
              {#if pathStatuses.length === 0}
                <div class="px-3 py-3.5 text-center text-xs text-text-soft">
                  No host directory POSIX ACLs granted to assistant user.
                </div>
              {:else}
                {#each pathStatuses as p}
                  {@const sub = [
                    p.reason || "",
                    Array.isArray(p.entries) ? `${p.entries.length} ACE(s)` : "",
                    p.error || "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                  <div
                    class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
                  >
                    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words font-mono text-xs">
                        {p.path}
                      </div>
                      {#if sub}
                        <div class="leading-[1.4] break-words text-xs text-text-soft">{sub}</div>
                      {/if}
                    </div>
                    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                      <Badge
                        text={p.mode || "read_only"}
                        variant={p.mode === "read_write" ? "warn" : "ok"}
                      />
                      <button
                        type="button"
                        class="btn btn-sm btn-danger"
                        onclick={() => void revokePathACL(p.path)}
                      >
                        Revoke ACL
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
          >
            <h4 class="m-0 text-[14px] font-semibold text-text">Grant Path ACL</h4>
            <div
              class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
            >
              <Field label="Host Directory Path">
                {#snippet children(id)}
                  <input
                    {id}
                    type="text"
                    placeholder="~/Documents/PersonalNotes or /path/to/dir"
                    bind:value={aclPath}
                  />
                {/snippet}
              </Field>
              <Field label="Access Mode">
                {#snippet children(id)}
                  <select {id} bind:value={aclMode}>
                    <option value="read_only">read_only</option>
                    <option value="read_write">read_write</option>
                  </select>
                {/snippet}
              </Field>
            </div>
            <Field label="Reason">
              {#snippet children(id)}
                <input {id} type="text" placeholder="reason (e.g. Obsidian vault)" bind:value={aclReason} />
              {/snippet}
            </Field>
            <div class="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                class="btn btn-sm btn-primary"
                onclick={() => void grantPathACL()}
              >
                Grant Path ACL
              </button>
            </div>
          </section>
        </div>

        <!-- Tab 3: Boundary & Grants -->
        <div class={`flex flex-col gap-3 min-w-0${activeTab === "boundary" ? "" : " hidden"}`}>
          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
          >
            <div class="flex items-center justify-between gap-2.5">
              <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
                <input
                  type="checkbox"
                  checked={untrustedAllow}
                  onchange={(ev) => void toggleUntrustedNetwork(ev.currentTarget.checked)}
                />
                <div class="flex flex-col gap-[1px] min-w-0">
                  <strong>Allow Untrusted Event Outbound Network</strong>
                  <div class="text-xs text-text-soft">
                    Controls Seatbelt outbound internet during untrusted event runs (untrusted_allow_network)
                  </div>
                </div>
              </label>
              <Badge text={untrustedAllow ? "On" : "Off"} variant={untrustedAllow ? "warn" : "ok"} />
            </div>

            <div class="grid grid-cols-2 max-md:grid-cols-1 gap-2.5">
              <div
                class="px-3 py-2.5 rounded-[10px] border border-border-subtle bg-surface-alt flex flex-col gap-1"
              >
                <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                  <strong>Trusted Turns</strong>
                  <Badge text="Online" variant="ok" />
                </div>
                <div class="text-xs text-text-soft">
                  Chat, timers, heartbeats, and trusted events have full {assistantUser} workspace access and outbound network.
                </div>
              </div>
              <div
                class="px-3 py-2.5 rounded-[10px] border border-border-subtle bg-surface-alt flex flex-col gap-1"
              >
                <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                  <strong>Untrusted Event Turns</strong>
                  <Badge text={untrustedAllow ? "Online" : "Offline"} variant={untrustedAllow ? "warn" : "neutral"} />
                </div>
                <div class="text-xs text-text-soft">
                  Run inside isolated ephemeral mktemp directories and always require once-only approval for sensitive tools.
                </div>
              </div>
            </div>
          </section>

          <section
            class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-1.5 min-w-0"
          >
            <div class="flex items-center justify-between gap-2.5">
              <h4 class="m-0 text-[14px] font-semibold text-text">Active Domain Grants</h4>
              <Badge text={String(activeGrants.length)} variant="neutral" />
            </div>
            <div class="flex flex-col border border-border-subtle rounded-[10px] bg-surface overflow-hidden">
              {#if activeGrants.length === 0}
                <div class="px-3 py-3.5 text-center text-xs text-text-soft">
                  No active domain-scoped grants.
                </div>
              {:else}
                {#each activeGrants as g}
                  {@const sub = [g.purpose || "", g.expires_at ? `expires: ${g.expires_at}` : ""]
                    .filter(Boolean)
                    .join(" · ")}
                  <div
                    class="flex items-center justify-between gap-3 px-3 py-2.5 border-b border-border-subtle last:border-b-0 hover:bg-surface-alt max-md:flex-col max-md:items-start"
                  >
                    <div class="min-w-0 flex-auto flex flex-col gap-[3px]">
                      <div class="flex items-center gap-1.5 flex-wrap text-[13px] font-semibold break-words">
                        <Badge text={g.domain || "vault"} variant="info" />
                        <Badge text={g.mode || "session"} variant="neutral" />
                        <span class="font-mono text-xs">#{g.channel_id}{g.topic_id ? ` / ${g.topic_id}` : ""}</span>
                      </div>
                      {#if sub}
                        <div class="leading-[1.4] break-words text-xs text-text-soft">{sub}</div>
                      {/if}
                    </div>
                    <div class="flex-none flex items-center gap-1.5 flex-wrap max-md:w-full max-md:justify-end">
                      <button
                        type="button"
                        class="btn btn-sm btn-danger"
                        onclick={() => void revokeGrant(g)}
                      >
                        Revoke
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>
          </section>
        </div>
      </div>
    </div>

    <div
      class="flex-none flex items-center justify-end gap-2 px-4 py-3 max-md:px-3.5 max-md:pt-2.5 max-md:pb-[calc(12px+env(safe-area-inset-bottom))] border-t border-border-subtle bg-surface"
    >
      <button type="button" class="btn btn-primary" onclick={handleClose}>Done</button>
    </div>
  {/if}
</div>
