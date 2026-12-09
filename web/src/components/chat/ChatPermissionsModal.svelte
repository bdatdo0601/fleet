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

<div class="settings-shell">
  {#if loading}
    <div class="loading-box">Loading permissions…</div>
  {:else if loadError}
    <div class="settings-content">
      <div class="alert-banner alert-danger">{loadError}</div>
    </div>
  {:else if activeData}
    <div class="settings-body">
      <nav class="settings-nav" aria-label="Permissions sections">
        <button
          type="button"
          class={`settings-nav-btn${activeTab === "events" ? " active" : ""}`}
          onclick={() => (activeTab = "events")}
        >
          <span>Event Trust</span>
          <span class="badge badge-neutral">{observed.length}</span>
        </button>
        <button
          type="button"
          class={`settings-nav-btn${activeTab === "acls" ? " active" : ""}`}
          onclick={() => (activeTab = "acls")}
        >
          <span>Host ACLs</span>
          <span class="badge badge-neutral">{pathStatuses.length}</span>
        </button>
        <button
          type="button"
          class={`settings-nav-btn${activeTab === "boundary" ? " active" : ""}`}
          onclick={() => (activeTab = "boundary")}
        >
          <span>Boundary &amp; Grants</span>
          <span class="badge badge-neutral">{activeGrants.length}</span>
        </button>
      </nav>

      <div class="settings-content">
        <!-- Tab 1: Event Trust -->
        <div class={`stack${activeTab === "events" ? "" : " hidden"}`}>
          <section class="settings-card perm-hero">
            <div class="perm-row-main">
              <div class="perm-row-title">
                <h4 class="card-title m-0">Event Trust Scanner</h4>
                <Badge text={assistantUser} variant="info" />
              </div>
              <div class="perm-stats small muted">
                {counts.trustedCount} trusted · {counts.untrustedCount} untrusted · {rules.length} rule(s)
              </div>
            </div>
            <div class="perm-row-actions">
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
              <div class="perm-suggest-panel">
                <div class="perm-suggest-head">
                  <div class="perm-row-actions">
                    <strong>Jev Scan Complete</strong>
                    <Badge text="0 new" variant="neutral" />
                  </div>
                  <button type="button" class="btn btn-sm" onclick={() => (suggestions = null)}>
                    Dismiss
                  </button>
                </div>
                <div class="perm-empty small muted">
                  No new event-trust rule suggestions for your unconfigured categories.
                </div>
              </div>
            {:else}
              <section class="perm-suggest-panel">
                <div class="perm-suggest-head">
                  <div class="perm-row-actions">
                    <strong>Jev Rule Suggestions</strong>
                    <Badge text={`${suggestions.length} ready`} variant="info" />
                  </div>
                  <div class="perm-row-actions">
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
                <div class="perm-list">
                  {#each suggestions as s}
                    {@const trustVal = suggestionTrust(s)}
                    {@const conf =
                      typeof s.confidence === "number" && s.confidence > 0
                        ? `${Math.round(s.confidence * 100)}% confidence`
                        : ""}
                    {@const meta = [s.reason || "", conf].filter(Boolean).join(" · ")}
                    <div class="perm-row">
                      <div class="perm-row-main">
                        <div class="perm-row-title">
                          <span class="mono">{s.source || "*"} / {s.type || "*"}</span>
                          {#if s.actor}
                            <Badge text={`actor: ${s.actor}`} variant="neutral" />
                          {/if}
                        </div>
                        {#if meta}
                          <div class="perm-row-meta small muted">{meta}</div>
                        {/if}
                      </div>
                      <div class="perm-row-actions">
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

          <section class="settings-card stack-sm">
            <div class="perm-section-head">
              <h4 class="card-title m-0">Observed Event Categories</h4>
              <Badge text={String(observed.length)} variant="neutral" />
            </div>
            <div class="perm-toolbar">
              <div class="perm-filter-group">
                <button
                  type="button"
                  class={`perm-filter-btn${filterMode === "all" ? " active" : ""}`}
                  onclick={() => (filterMode = "all")}
                >
                  All ({observed.length})
                </button>
                <button
                  type="button"
                  class={`perm-filter-btn${filterMode === "untrusted" ? " active" : ""}`}
                  onclick={() => (filterMode = "untrusted")}
                >
                  Untrusted ({counts.untrustedCount})
                </button>
                <button
                  type="button"
                  class={`perm-filter-btn${filterMode === "trusted" ? " active" : ""}`}
                  onclick={() => (filterMode = "trusted")}
                >
                  Trusted ({counts.trustedCount})
                </button>
              </div>
              <input
                type="search"
                class="perm-search"
                placeholder="Filter source, type, or actor…"
                aria-label="Filter observed event categories"
                bind:value={searchQuery}
              />
            </div>
            <div class="perm-list">
              {#if filteredObserved.length === 0}
                <div class="perm-empty small muted">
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
                  <div class="perm-row">
                    <div class="perm-row-main">
                      <div class="perm-row-title">
                        <span class="mono">{ev.source || "?"} · {ev.type || "?"}</span>
                        {#if ev.sample_actor}
                          <Badge text={`actor: ${ev.sample_actor}`} variant="neutral" />
                        {/if}
                      </div>
                      {#if subParts.length > 0}
                        <div class="perm-row-meta small muted">{subParts.join(" · ")}</div>
                      {/if}
                    </div>
                    <div class="perm-row-actions">
                      <span class="perm-count-pill">{ev.count || 0}×</span>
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

          <section class="settings-card stack-sm">
            <div class="perm-section-head">
              <h4 class="card-title m-0">Configured Trust Rules</h4>
              <Badge text={String(rules.length)} variant="neutral" />
            </div>
            <div class="perm-list">
              {#if rules.length === 0}
                <div class="perm-empty small muted">No custom event trust rules configured.</div>
              {:else}
                {#each rules as r}
                  <div class="perm-row">
                    <div class="perm-row-main">
                      <div class="perm-row-title">
                        <span class="mono">{r.source || "*"} / {r.type || "*"}</span>
                        {#if r.actor}
                          <Badge text={`actor: ${r.actor}`} variant="neutral" />
                        {/if}
                      </div>
                      {#if r.note}
                        <div class="perm-row-meta small muted">{r.note}</div>
                      {/if}
                    </div>
                    <div class="perm-row-actions">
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

            <details class="perm-disclosure">
              <summary>+ Add Custom Event Trust Rule</summary>
              <div class="stack-sm mt-2">
                <div class="grid-2">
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
                <div class="actions-row">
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
        <div class={`stack${activeTab === "acls" ? "" : " hidden"}`}>
          <section class="settings-card stack-sm">
            <div class="perm-section-head">
              <h4 class="card-title m-0">Granted Host Directories</h4>
              <Badge text={String(pathStatuses.length)} variant="neutral" />
            </div>
            <div class="small muted">
              Only explicit paths below (excluding secrets such as ~/.ssh, ~/.fleet, Keychains) are readable by {assistantUser}.
            </div>
            <div class="perm-list">
              {#if pathStatuses.length === 0}
                <div class="perm-empty small muted">No host directory POSIX ACLs granted to assistant user.</div>
              {:else}
                {#each pathStatuses as p}
                  {@const sub = [
                    p.reason || "",
                    Array.isArray(p.entries) ? `${p.entries.length} ACE(s)` : "",
                    p.error || "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                  <div class="perm-row">
                    <div class="perm-row-main">
                      <div class="perm-row-title mono">{p.path}</div>
                      {#if sub}
                        <div class="perm-row-meta small muted">{sub}</div>
                      {/if}
                    </div>
                    <div class="perm-row-actions">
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

          <section class="settings-card stack-sm">
            <h4 class="card-title m-0">Grant Path ACL</h4>
            <div class="grid-2">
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
            <div class="actions-row">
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
        <div class={`stack${activeTab === "boundary" ? "" : " hidden"}`}>
          <section class="settings-card stack">
            <div class="settings-card-head">
              <label class="check-row settings-feature-toggle">
                <input
                  type="checkbox"
                  checked={untrustedAllow}
                  onchange={(ev) => void toggleUntrustedNetwork(ev.currentTarget.checked)}
                />
                <div class="settings-feature-title">
                  <strong>Allow Untrusted Event Outbound Network</strong>
                  <div class="small muted">
                    Controls Seatbelt outbound internet during untrusted event runs (untrusted_allow_network)
                  </div>
                </div>
              </label>
              <Badge text={untrustedAllow ? "On" : "Off"} variant={untrustedAllow ? "warn" : "ok"} />
            </div>

            <div class="perm-boundary-grid">
              <div class="perm-boundary-box">
                <div class="perm-row-title">
                  <strong>Trusted Turns</strong>
                  <Badge text="Online" variant="ok" />
                </div>
                <div class="small muted">
                  Chat, timers, heartbeats, and trusted events have full {assistantUser} workspace access and outbound network.
                </div>
              </div>
              <div class="perm-boundary-box">
                <div class="perm-row-title">
                  <strong>Untrusted Event Turns</strong>
                  <Badge text={untrustedAllow ? "Online" : "Offline"} variant={untrustedAllow ? "warn" : "neutral"} />
                </div>
                <div class="small muted">
                  Run inside isolated ephemeral mktemp directories and always require once-only approval for sensitive tools.
                </div>
              </div>
            </div>
          </section>

          <section class="settings-card stack-sm">
            <div class="perm-section-head">
              <h4 class="card-title m-0">Active Domain Grants</h4>
              <Badge text={String(activeGrants.length)} variant="neutral" />
            </div>
            <div class="perm-list">
              {#if activeGrants.length === 0}
                <div class="perm-empty small muted">No active domain-scoped grants.</div>
              {:else}
                {#each activeGrants as g}
                  {@const sub = [g.purpose || "", g.expires_at ? `expires: ${g.expires_at}` : ""]
                    .filter(Boolean)
                    .join(" · ")}
                  <div class="perm-row">
                    <div class="perm-row-main">
                      <div class="perm-row-title">
                        <Badge text={g.domain || "vault"} variant="info" />
                        <Badge text={g.mode || "session"} variant="neutral" />
                        <span class="mono">#{g.channel_id}{g.topic_id ? ` / ${g.topic_id}` : ""}</span>
                      </div>
                      {#if sub}
                        <div class="perm-row-meta small muted">{sub}</div>
                      {/if}
                    </div>
                    <div class="perm-row-actions">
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

    <div class="settings-footer">
      <button type="button" class="btn btn-primary" onclick={handleClose}>Done</button>
    </div>
  {/if}
</div>
