<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    type DomainGrantRecord,
    type EventTrustRule,
    type EventTrustSuggestion,
    type HITLScorecardConfig,
    type PermissionsData,
    type PermissionsTabId,
    removeAppliedSuggestions,
    suggestionTrust,
    toTrustRulePayload,
  } from "../../lib/chat/permissions";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import ModalSidebarNav, { type ModalSidebarTab } from "./ModalSidebarNav.svelte";
  import PermissionGrantsTab from "./permissions/PermissionGrantsTab.svelte";
  import PermissionRulesTab from "./permissions/PermissionRulesTab.svelte";

  interface Props {
    initialTab?: PermissionsTabId;
    onChanged?: () => void;
    onClose?: () => void;
  }

  let { initialTab = "events", onChanged = undefined, onClose = undefined }: Props = $props();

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

  const untrustedAllow = $derived(Boolean(loadedData?.untrusted_allow_network));
  const ownerHostExec = $derived(Boolean(loadedData?.owner_host_exec));

  const scorecard = $derived<HITLScorecardConfig>(
    loadedData?.hitl_scorecard ??
      loadedScorecard ?? { auto_min: 80, ask_below: 20, allow_scored_host_auto: false },
  );

  const rules = $derived(
    Array.isArray(loadedData?.owner_policy?.event_trust) ? loadedData.owner_policy.event_trust : [],
  );

  const observed = $derived(Array.isArray(loadedData?.observed_events) ? loadedData.observed_events : []);
  const pathStatuses = $derived(Array.isArray(loadedData?.path_statuses) ? loadedData.path_statuses : []);
  const activeGrants = $derived(Array.isArray(loadedData?.active_grants) ? loadedData.active_grants : []);
  const assistantUser = $derived(loadedData?.assistant_user || "fleet-assistant");

  const trustedSuggestions = $derived(
    Array.isArray(suggestions) ? suggestions.filter((s) => suggestionTrust(s) === "trusted") : [],
  );

  const tabs = $derived<readonly ModalSidebarTab<PermissionsTabId>[]>([
    { id: "events", label: "Event Trust", badge: observed.length },
    { id: "acls", label: "Host ACLs", badge: pathStatuses.length },
    { id: "boundary", label: "Boundary & Grants", badge: activeGrants.length },
  ]);

  async function reload() {
    loading = loadedData === null;
    loadError = "";

    try {
      const [permData, hitlData] = await Promise.all([
        api<PermissionsData>("GET", "/v1/assistant/permissions"),
        api<{ hitl?: { scorecard?: HITLScorecardConfig } }>("GET", "/v1/assistant/hitl").catch(() => null),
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
    void reload();
  });

  async function runMutation(fn: () => Promise<void>, toastMsg: string, toastKind: "ok" | "info" = "ok") {
    try {
      await fn();
      appStore.toast(toastMsg, toastKind);
      await reload();
      onChanged?.();

      return true;
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Action failed") || "Action failed", "error");

      return false;
    }
  }

  async function updateScorecard(cfg: HITLScorecardConfig) {
    await runMutation(async () => {
      const res = await api<{ hitl?: { scorecard?: HITLScorecardConfig } }>("PUT", "/v1/assistant/hitl", {
        scorecard: cfg,
      });

      if (res.hitl?.scorecard) {
        loadedScorecard = res.hitl.scorecard;
      }
    }, "HITL scorecard updated");
  }

  async function scanAndSuggest() {
    scanning = true;

    try {
      const res = await api<{ suggestions?: EventTrustSuggestion[] }>(
        "POST",
        "/v1/assistant/permissions/event-trust/suggest",
        {},
      );

      suggestions = Array.isArray(res.suggestions) ? res.suggestions : [];
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Action failed") || "Action failed", "error");
    } finally {
      scanning = false;
    }
  }

  async function applySuggestionList(items: EventTrustSuggestion[]) {
    if (items.length === 0) {
      return;
    }

    const payloads = items.map((s) => toTrustRulePayload(s, "jev suggestion"));
    suggestions = removeAppliedSuggestions(suggestions, items);

    const ok = await runMutation(async () => {
      for (const rule of payloads) {
        await api("PUT", "/v1/assistant/permissions/event-trust", rule);
      }
    }, `Applied ${payloads.length} event trust rule${payloads.length === 1 ? "" : "s"}`);

    if (!ok) {
      await reload();
    }
  }

  async function applyBatch(onlyTrusted: boolean) {
    const list = onlyTrusted ? trustedSuggestions : suggestions || [];

    if (list.length === 0) {
      return;
    }

    if (onlyTrusted) {
      applyingTrusted = true;
    } else {
      applyingAll = true;
    }

    try {
      await applySuggestionList(list);
    } finally {
      if (onlyTrusted) {
        applyingTrusted = false;
      } else {
        applyingAll = false;
      }
    }
  }

  function deleteRule(rule: EventTrustRule) {
    const q = new URLSearchParams({
      source: rule.source || "",
      type: rule.type || "",
      actor: rule.actor || "",
    });

    return runMutation(
      () => api("DELETE", `/v1/assistant/permissions/event-trust?${q.toString()}`).then(() => undefined),
      "Event trust rule removed",
      "info",
    );
  }

  function revokeGrant(g: DomainGrantRecord) {
    const q = new URLSearchParams({
      channel: g.channel_id || "",
      topic_id: g.topic_id || "",
      domain: g.domain || "",
    });

    return runMutation(
      () => api("DELETE", `/v1/assistant/permissions/grants?${q.toString()}`).then(() => undefined),
      "Domain grant revoked",
      "info",
    );
  }
</script>

<ModalSidebarNav
  {loading}
  loadingText="Loading permissions…"
  {loadError}
  ready={Boolean(loadedData)}
  {tabs}
  bind:activeTab
  navLabel="Permissions sections"
>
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
    onApplyAllSuggestions={() => void applyBatch(false)}
    onApplyTrustedSuggestions={() => void applyBatch(true)}
    onUpsertRule={(rule) =>
      void runMutation(
        () => api("PUT", "/v1/assistant/permissions/event-trust", rule).then(() => undefined),
        "Event trust rule saved",
      )}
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
    onGrantPathACL={(path, mode, reason) =>
      runMutation(
        () => api("POST", "/v1/assistant/permissions/paths", { path, mode, reason }).then(() => undefined),
        "Host path POSIX ACL granted",
      )}
    onRevokePathACL={(path) =>
      void runMutation(
        () => api("DELETE", `/v1/assistant/permissions/paths?path=${encodeURIComponent(path)}`).then(() => undefined),
        "Host path POSIX ACL revoked",
        "info",
      )}
    onToggleUntrustedNetwork={(allow) =>
      void runMutation(
        () => api("PUT", "/v1/assistant/permissions/untrusted-network", { allow }).then(() => undefined),
        `Untrusted event network ${allow ? "enabled" : "disabled"}`,
      )}
    onToggleOwnerHostExec={(allow) =>
      void runMutation(
        () => api("PUT", "/v1/assistant/permissions/owner-host-exec", { allow }).then(() => undefined),
        `Owner host exec ${allow ? "enabled" : "disabled"}`,
      )}
    onUpdateScorecard={updateScorecard}
    onRevokeGrant={(g) => void revokeGrant(g)}
  />

  {#snippet footer()}
    <button type="button" class="btn btn-primary" onclick={() => (onClose ? onClose() : appStore.closeModal())}>
      Done
    </button>
  {/snippet}
</ModalSidebarNav>
