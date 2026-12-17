<script module lang="ts">
  import { appStore } from "../../lib/stores/app.svelte";
  import ChatPermissionsModalSelf from "./ChatPermissionsModal.svelte";

  export function openAssistantPermissionsModal(onChanged?: () => void) {
    appStore.openModal(
      "Permissions & Event Trust",
      ChatPermissionsModalSelf,
      {
        onChanged,
        onClose: () => appStore.closeModal(),
      },
      { wide: true },
    );
  }
</script>

<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    type DomainGrantRecord,
    type EventTrustRule,
    type EventTrustSuggestion,
    type HITLScorecardConfig,
    type PermissionsData,
    type PermissionsHandlers,
    type PermissionsTabId,
    removeAppliedSuggestions,
    suggestionTrust,
    toTrustRulePayload,
  } from "../../lib/chat/permissions";
  import { readErrorMessage } from "../../lib/decode";
  import { ALERT_DANGER_CLS } from "../../lib/uiClasses";
  import PermissionGrantsTab from "./permissions/PermissionGrantsTab.svelte";
  import PermissionRulesTab from "./permissions/PermissionRulesTab.svelte";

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
  let loadedScorecard = $state<HITLScorecardConfig | null>(null);
  let loading = $state(false);
  let loadError = $state("");

  let activeTab = $state<PermissionsTabId>("events");
  let suggestions = $state<EventTrustSuggestion[] | null>(null);
  let scanning = $state(false);
  let applyingAll = $state(false);
  let applyingTrusted = $state(false);

  $effect(() => {
    if (initialTab === "events" || initialTab === "acls" || initialTab === "boundary") {
      activeTab = initialTab;
    }
  });

  const activeData = $derived(dataProp !== undefined ? dataProp : loadedData);
  const untrustedAllow = $derived(Boolean(activeData?.untrusted_allow_network));
  const ownerHostExec = $derived(Boolean(activeData?.owner_host_exec));

  const scorecard = $derived<HITLScorecardConfig>(
    activeData?.hitl_scorecard ??
      loadedScorecard ?? { auto_min: 80, ask_below: 20, allow_scored_host_auto: false },
  );

  const rules = $derived(
    Array.isArray(activeData?.owner_policy?.event_trust) ? activeData.owner_policy.event_trust : [],
  );

  const observed = $derived(
    Array.isArray(activeData?.observed_events) ? activeData.observed_events : [],
  );

  const pathStatuses = $derived(
    Array.isArray(activeData?.path_statuses) ? activeData.path_statuses : [],
  );

  const activeGrants = $derived(
    Array.isArray(activeData?.active_grants) ? activeData.active_grants : [],
  );

  const assistantUser = $derived(activeData?.assistant_user || "fleet-assistant");

  const trustedSuggestions = $derived(
    Array.isArray(suggestions) ? suggestions.filter((s) => suggestionTrust(s) === "trusted") : [],
  );

  async function reload() {
    if (dataProp !== undefined) {
      return;
    }

    loading = loadedData === null;
    loadError = "";

    try {
      const [permData, hitlData] = await Promise.all([
        api<PermissionsData>("GET", "/v1/assistant/permissions"),
        api<{ hitl?: { scorecard?: HITLScorecardConfig } }>("GET", "/v1/assistant/hitl").catch(
          () => null,
        ),
      ]);

      loadedData = permData;
      loadedScorecard = hitlData?.hitl?.scorecard ?? null;
    } catch (err) {
      loadError = readErrorMessage(err, "Failed loading permissions");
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

  function handleError(err: Error, fallback = "Action failed") {
    if (handlersProp?.onError) {
      handlersProp.onError(err);

      return;
    }

    appStore.toast(err.message || fallback, "error");
  }

  async function updateScorecard(cfg: HITLScorecardConfig) {
    if (handlersProp?.onUpdateScorecard) {
      await handlersProp.onUpdateScorecard(cfg);

      return;
    }

    try {
      const res = await api<{ hitl?: { scorecard?: HITLScorecardConfig } }>(
        "PUT",
        "/v1/assistant/hitl",
        { scorecard: cfg },
      );

      if (res?.hitl?.scorecard) {
        loadedScorecard = res.hitl.scorecard;
      }

      appStore.toast("HITL scorecard updated", "ok");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
    }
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
    }
  }

  async function toggleOwnerHostExec(allow: boolean) {
    if (handlersProp?.onToggleOwnerHostExec) {
      await handlersProp.onToggleOwnerHostExec(allow);

      return;
    }

    try {
      await api("PUT", "/v1/assistant/permissions/owner-host-exec", { allow });
      appStore.toast(`Owner host exec ${allow ? "enabled" : "disabled"}`, "ok");
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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

      appStore.toast(
        `Applied ${payloads.length} event trust rule${payloads.length === 1 ? "" : "s"}`,
        "ok",
      );
      await reload();
      notifyChanged();
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
    }
  }

  async function grantPathACL(path: string, mode: string, reason: string) {
    const req = { path, mode, reason };

    if (handlersProp?.onGrantPathACL) {
      await handlersProp.onGrantPathACL(req);

      return false;
    }

    try {
      await api("POST", "/v1/assistant/permissions/paths", req);
      appStore.toast("Host path POSIX ACL granted", "ok");
      await reload();
      notifyChanged();

      return true;
    } catch (err) {
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));

      return false;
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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
      handleError(err instanceof Error ? err : new Error(readErrorMessage(err, "Action failed")));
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
      <div class={ALERT_DANGER_CLS}>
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
        <PermissionRulesTab
          active={activeTab === "events"}
          {assistantUser}
          {rules}
          {observed}
          {suggestions}
          {scanning}
          {applyingAll}
          {applyingTrusted}
          onScanAndSuggest={() => void scanAndSuggest()}
          onDismissSuggestions={() => {
            suggestions = null;
          }}
          onApplySuggestionList={(items) => void applySuggestionList(items)}
          onApplyAllSuggestions={() => void applyAllSuggestions()}
          onApplyTrustedSuggestions={() => void applyTrustedSuggestions()}
          onUpsertRule={(rule) => void upsertRule(rule)}
          onDeleteRule={(rule) => void deleteRule(rule)}
        />

        <PermissionGrantsTab
          {activeTab}
          {assistantUser}
          {untrustedAllow}
          {ownerHostExec}
          {scorecard}
          {pathStatuses}
          {activeGrants}
          onGrantPathACL={grantPathACL}
          onRevokePathACL={(path) => void revokePathACL(path)}
          onToggleUntrustedNetwork={(allow) => void toggleUntrustedNetwork(allow)}
          onToggleOwnerHostExec={(allow) => void toggleOwnerHostExec(allow)}
          onUpdateScorecard={updateScorecard}
          onRevokeGrant={(g) => void revokeGrant(g)}
        />
      </div>
    </div>

    <div
      class="flex-none flex items-center justify-end gap-2 px-4 py-3 max-md:px-3.5 max-md:pt-2.5 max-md:pb-[calc(12px+env(safe-area-inset-bottom))] border-t border-border-subtle bg-surface"
    >
      <button type="button" class="btn btn-primary" onclick={handleClose}>Done</button>
    </div>
  {/if}
</div>
