<script module lang="ts">
  export { openAgentInspectModal } from "../../lib/agentsModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import {
    agentStateVariant,
    canControlSession,
    capabilityBadgeItems,
    closeSession,
    parseQuestionOptions,
    type RespondPayload,
    respondToPendingSession,
    sessionCaps,
  } from "../../lib/agents";
  import { api, formatDuration, relTime } from "../../lib/api";
  import { resolveSessionDeepLink } from "../../lib/chat/sessions";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentArtifactEntry, AgentSession } from "../../lib/types";
  import {
    ALERT_DANGER_CLS,
    CARD_CLS,
    CODE_PRE_CLS,
    EMPTY_BOX_CLS,
    KV_DD_CLS,
    KV_DT_CLS,
    KV_GRID_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import AgentTranscriptPanel, { type InspectTab } from "./AgentTranscriptPanel.svelte";

  interface Props {
    sessionId: string;
    initialDetail?: AgentSession | null;
    initialArtifacts?: AgentArtifactEntry[];
    onChanged?: () => void | Promise<void>;
  }

  let { sessionId, initialDetail = null, initialArtifacts = [], onChanged }: Props = $props();

  let detail = $state<AgentSession | null>(untrack(() => initialDetail));
  let artifacts = $state<AgentArtifactEntry[]>(untrack(() => initialArtifacts));
  let loadingInitial = $state(untrack(() => !initialDetail));
  let loadError = $state("");

  let modalTab = $state<InspectTab>("digest");
  let renameValue = $state(untrack(() => initialDetail?.name || ""));
  let renameDirty = $state(false);
  let renaming = $state(false);
  let actionBusy = $state(false);
  let answerText = $state("");
  let noteDirty = $state(false);
  let isMounted = true;

  $effect(() => {
    return () => {
      isMounted = false;
    };
  });

  async function reloadSessionDetail(preserveRename = false) {
    try {
      const [dRes, aRes] = await Promise.all([
        api<{ session: AgentSession }>("GET", `/v1/sessions/${encodeURIComponent(sessionId)}`),
        api<{ artifacts?: AgentArtifactEntry[] }>(
          "GET",
          `/v1/sessions/${encodeURIComponent(sessionId)}/artifacts`
        ),
      ]);

      detail = dRes.session;
      artifacts = aRes.artifacts || [];

      if (!(preserveRename || renameDirty)) {
        renameValue = dRes.session.name || "";
      }

      if (isMounted && appStore.activeModal) {
        appStore.activeModal.title = `Session: ${dRes.session.name || dRes.session.session_id}`;
      }

      loadError = "";
    } catch (err) {
      loadError = err instanceof Error ? err.message : "Failed to load session";
    } finally {
      loadingInitial = false;
    }
  }

  $effect(() => {
    if (!initialDetail) {
      void reloadSessionDetail();
    }
  });

  $effect(() => {
    if (typeof window === "undefined") {
      return;
    }

    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
      const customEv = ev as CustomEvent<{ type?: string; payload?: { data?: Partial<AgentSession> } }>;

      if (customEv.detail?.type !== "session_progress") {
        return;
      }

      const updated = customEv.detail.payload?.data;

      if (updated && updated.session_id === sessionId && detail) {
        detail = { ...detail, ...updated };
      }
    };

    window.addEventListener("fleet-sse", onSSE);

    return () => {
      window.removeEventListener("fleet-sse", onSSE);
    };
  });

  const detailCaps = $derived(sessionCaps(detail));
  const linkInfo = $derived(detail ? resolveSessionDeepLink(detail) : null);
  const capBadges = $derived(capabilityBadgeItems(detailCaps));
  const pending = $derived(detail?.pending_action || null);
  const isWait = $derived(detail?.state === "waiting_permission" || detail?.state === "waiting_question");
  const remoteApproveOK = $derived(isWait && Boolean(detailCaps.remote_approve?.ok));

  const questionOptions = $derived(
    detail?.state === "waiting_question" && pending ? parseQuestionOptions(pending.options) : []
  );

  const canControl = $derived(
    detail ? canControlSession(detail, appStore.isAdmin, appStore.caller?.name) : false
  );

  function syncEditingFlag() {
    appStore.editing = Boolean(renameDirty || noteDirty || answerText.trim());
  }

  async function sendPendingAction(payload: RespondPayload) {
    if (!detail || actionBusy) {
      return;
    }

    actionBusy = true;

    const ok = await respondToPendingSession(detail.session_id, payload, async () => {
      appStore.closeModal();
      await onChanged?.();
    });

    if (!ok) {
      actionBusy = false;
    }
  }

  function submitFreeAnswer() {
    const txt = answerText.trim();

    if (!txt) {
      appStore.toast("Answer text is required", "warn");

      return;
    }

    void sendPendingAction({ action_id: pending?.action_id || "", decision: "answer", answer: txt });
  }

  async function handleRename() {
    if (!detail || renaming) {
      return;
    }

    renaming = true;

    try {
      const res = await api<{ name: string }>(
        "POST",
        `/v1/sessions/${encodeURIComponent(detail.session_id)}/rename`,
        { name: renameValue.trim() }
      );

      appStore.toast(`Renamed -> ${res.name}`, "ok");
      renameDirty = false;
      syncEditingFlag();
      await reloadSessionDetail(false);
      await onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Rename failed", "error");
    } finally {
      renaming = false;
    }
  }

  async function handleCloseSession() {
    if (!detail) {
      return;
    }

    await closeSession(detail, async () => {
      appStore.closeModal();
      await onChanged?.();
    });
  }
</script>

{#if loadingInitial}
  <div class={EMPTY_BOX_CLS}>Loading session…</div>
{:else if loadError && !detail}
  <div class={ALERT_DANGER_CLS}>{loadError}</div>
{:else if detail}
  <div class="grid gap-3 min-w-0">
    {#if pending}
      {@const bannerTone =
        detail.state === "waiting_process"
          ? "bg-accent-soft text-accent-text"
          : "bg-warn-bg text-warn-text"}
      {@const pendingMeta = [pending.kind, pending.tool, pending.event].filter(Boolean).join(" / ")}
      <div
        class={`flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] ${bannerTone}`}
      >
        <div>
          <strong>{`${detail.state} (${formatDuration(detail.waiting_seconds || 0)})`}</strong>
          {" · "}
          <span class="font-mono text-xs">{pendingMeta}</span>
          {#if pending.detail}
            <div class="font-mono text-xs mt-1">{pending.detail}</div>
          {/if}
          {#if isWait && canControl}
            <div class="flex flex-wrap items-center gap-1.5 mt-2">
              {#if remoteApproveOK && detail.state === "waiting_permission"}
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={actionBusy}
                  onclick={() =>
                    sendPendingAction({ action_id: pending.action_id || "", decision: "approve" })}
                >
                  Approve
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  disabled={actionBusy}
                  onclick={() =>
                    sendPendingAction({ action_id: pending.action_id || "", decision: "deny" })}
                >
                  Deny
                </button>
              {:else if remoteApproveOK && detail.state === "waiting_question"}
                {#each questionOptions as opt, idx}
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={actionBusy}
                    onclick={() =>
                      sendPendingAction({
                        action_id: pending.action_id || "",
                        decision: "answer",
                        option_index: idx + 1,
                        answer: opt,
                      })}
                  >
                    {opt}
                  </button>
                {/each}
                <input
                  type="text"
                  class="flex-[1_1_200px] min-w-0"
                  placeholder="Reply to question…"
                  disabled={actionBusy}
                  bind:value={answerText}
                  oninput={syncEditingFlag}
                />
                <button type="button" class="btn btn-sm" disabled={actionBusy} onclick={submitFreeAnswer}>
                  Send Answer
                </button>
              {:else if linkInfo?.kind === "web" && linkInfo.url}
                <a
                  href={linkInfo.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  class="btn btn-sm btn-primary"
                  title={linkInfo.hint}
                >
                  {linkInfo.label}
                </a>
              {:else}
                {@const uiHint = String(detailCaps.remote_ui || "provider app").replace(/_/g, " ")}
                <Badge text={`Approve in ${uiHint}`} variant="neutral" />
              {/if}
            </div>
          {/if}
        </div>
      </div>
    {/if}

    <div class={CARD_CLS}>
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">{detail.name || detail.session_id}</h3>
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge text={`${detail.harness}:${detail.backend || "rex"}`} variant="neutral" />
          <Badge
            text={`${detail.state}${detail.live ? "" : " (stale)"}`}
            variant={agentStateVariant(detail.state, detail.live)}
          />
          {#if linkInfo?.kind === "web" && linkInfo.url}
            <a
              href={linkInfo.url}
              target="_blank"
              rel="noopener noreferrer"
              class="btn btn-sm"
              title={linkInfo.hint}
            >
              {linkInfo.label}
            </a>
          {/if}
          <CopyButton text={detail.session_id} label="Copy ID" />
        </div>
      </div>

      <dl class={KV_GRID_CLS}>
        <dt class={KV_DT_CLS}>Session ID</dt>
        <dd class={`${KV_DD_CLS} font-mono text-xs`}>{detail.session_id}</dd>
        <dt class={KV_DT_CLS}>Device / Backend</dt>
        <dd class={KV_DD_CLS}>
          {`${detail.device || ""} · ${detail.harness || ""}:${detail.backend || ""}${detail.pid ? ` (pid ${detail.pid})` : ""}`}
        </dd>
        <dt class={KV_DT_CLS}>Repo / Branch</dt>
        <dd class={`${KV_DD_CLS} font-mono text-xs`}>
          {detail.repo ? `${detail.repo}${detail.branch ? `@${detail.branch}` : ""}` : "-"}
        </dd>
        <dt class={KV_DT_CLS}>Working Dir</dt>
        <dd class={`${KV_DD_CLS} font-mono text-xs`}>{detail.cwd || "-"}</dd>
        {#if detail.close_reason}
          <dt class={KV_DT_CLS}>Close Reason</dt>
          <dd class={`${KV_DD_CLS} font-mono text-xs`}>{detail.close_reason}</dd>
        {/if}
        {#if detail.external_links && detail.external_links.length > 0}
          <dt class={KV_DT_CLS}>Links</dt>
          <dd class={KV_DD_CLS}><ExternalLinkChips links={detail.external_links} max={5} /></dd>
        {/if}
        <dt class={KV_DT_CLS}>Updated</dt>
        <dd class={KV_DD_CLS}>
          {`${relTime(detail.updated_at)} (started ${relTime(detail.started_at)})`}
        </dd>
      </dl>

      <div class="flex flex-wrap items-center gap-1.5 mt-2">
        {#each capBadges as item (item.label)}
          <Badge text={item.text} variant={item.variant} title={item.title} />
        {/each}
      </div>
    </div>

    {#if detail.live_progress}
      {@const lp = detail.live_progress}
      <div class={CARD_CLS}>
        <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
          <h3 class="m-0 text-[14px] font-semibold text-text">Live Progress</h3>
          {#if lp.updated_at}
            <span class="text-xs text-text-soft">{relTime(lp.updated_at)}</span>
          {/if}
        </div>
        {#if lp.phase}
          <div class="text-xs">{lp.phase}</div>
        {/if}
        {#if Array.isArray(lp.steps) && lp.steps.length > 0}
          <ul class="text-xs mt-1">
            {#each lp.steps as st}
              <li>{`[${st.status || "pending"}] ${st.title || ""}`}</li>
            {/each}
          </ul>
        {/if}
        {#if Array.isArray(lp.files_touched) && lp.files_touched.length > 0}
          <div class="font-mono text-xs text-text-soft mt-1">{`Files: ${lp.files_touched.join(", ")}`}</div>
        {/if}
        {#if lp.last_error}
          <div class={`${ALERT_DANGER_CLS} mt-1`}>{lp.last_error}</div>
        {/if}
        {#if lp.recent_text}
          <pre class={`${CODE_PRE_CLS} mt-1`}>{lp.recent_text}</pre>
        {/if}
      </div>
    {/if}

    {#if canControl}
      <div class="flex flex-wrap items-center gap-1.5">
        <input
          type="text"
          class="flex-[1_1_200px] min-w-0"
          aria-label="Session handle"
          placeholder="session name"
          bind:value={renameValue}
          oninput={() => {
            renameDirty = true;
            syncEditingFlag();
          }}
        />
        <button type="button" class="btn btn-sm" disabled={renaming} onclick={handleRename}>
          Rename
        </button>
        {#if detail.state !== "closed" && detail.state !== "exited"}
          <button type="button" class="btn btn-sm btn-danger" onclick={handleCloseSession}>
            Close Session
          </button>
        {/if}
      </div>
    {/if}

    <AgentTranscriptPanel
      {detail}
      {artifacts}
      bind:modalTab
      onNoteAdded={(note) => {
        if (detail) {
          detail = { ...detail, notes: [note, ...(detail.notes || [])] };
        }
      }}
      onEditingNoteChange={(dirty) => {
        noteDirty = dirty;
        syncEditingFlag();
      }}
      {onChanged}
    />
  </div>
{/if}
