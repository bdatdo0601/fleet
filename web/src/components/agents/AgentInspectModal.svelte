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
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentArtifactEntry, AgentSession, AgentSessionNote } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import AgentFollowUpForm from "./AgentFollowUpForm.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";

  type InspectTab = "digest" | "followup" | "artifacts" | "events" | "notes";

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

  let artifactLoading = $state(false);
  let artifactContent = $state<string | null>(null);
  let artifactError = $state<unknown>(null);

  let noteBody = $state("");
  let addingNote = $state(false);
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
        api<{ artifacts?: AgentArtifactEntry[] }>("GET", `/v1/sessions/${encodeURIComponent(sessionId)}/artifacts`),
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
  const capBadges = $derived(capabilityBadgeItems(detailCaps));
  const pending = $derived(detail?.pending_action || null);
  const isWait = $derived(detail?.state === "waiting_permission" || detail?.state === "waiting_question");
  const remoteApproveOK = $derived(isWait && Boolean(detailCaps.remote_approve?.ok));

  const questionOptions = $derived(
    detail?.state === "waiting_question" && pending ? parseQuestionOptions(pending.options) : [],
  );

  const canControl = $derived(
    detail ? canControlSession(detail, appStore.isAdmin, appStore.caller?.name) : false,
  );

  const events = $derived(detail?.events || []);
  const notes = $derived(detail?.notes || []);

  function syncEditingFlag() {
    appStore.editing = Boolean(renameDirty || noteBody.trim() || answerText.trim());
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
      const res = await api<{ name: string }>("POST", `/v1/sessions/${encodeURIComponent(detail.session_id)}/rename`, {
        name: renameValue.trim(),
      });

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

  async function readRemoteArtifact(query: string) {
    if (!detail) {
      return;
    }

    artifactLoading = true;
    artifactContent = null;
    artifactError = null;

    try {
      const res = await api<{ content?: string }>(
        "GET",
        `/v1/sessions/${encodeURIComponent(detail.session_id)}/artifacts/read?${query}`,
      );

      artifactContent = res.content || "(empty)";
    } catch (err) {
      artifactError = err;
    } finally {
      artifactLoading = false;
    }
  }

  async function handleAddNote(ev: SubmitEvent) {
    ev.preventDefault();

    if (!detail || addingNote) {
      return;
    }

    const body = noteBody.trim();

    if (!body) {
      return;
    }

    addingNote = true;

    try {
      const res = await api<{ note: AgentSessionNote }>(
        "POST",
        `/v1/sessions/${encodeURIComponent(detail.session_id)}/notes`,
        { body },
      );

      detail = {
        ...detail,
        notes: [res.note, ...(detail.notes || [])],
      };
      noteBody = "";
      syncEditingFlag();
      appStore.toast("Note added", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to add note", "error");
    } finally {
      addingNote = false;
    }
  }
</script>

{#if loadingInitial}
  <div
    class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
  >
    Loading session…
  </div>
{:else if loadError && !detail}
  <div
    class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text"
  >
    {loadError}
  </div>
{:else if detail}
  <div class="grid gap-3 min-w-0">
    {#if pending}
      {@const bannerTone = detail.state === "waiting_process" ? "bg-accent-soft text-accent-text" : "bg-warn-bg text-warn-text"}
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
              {:else}
                {@const uiHint = String(detailCaps.remote_ui || "provider app").replace(/_/g, " ")}
                <Badge text={`Approve in ${uiHint}`} variant="neutral" />
              {/if}
            </div>
          {/if}
        </div>
      </div>
    {/if}

    <div
      class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
        <h3 class="m-0 text-[14px] font-semibold text-text">{detail.name || detail.session_id}</h3>
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge text={`${detail.harness}:${detail.backend || "rex"}`} variant="neutral" />
          <Badge
            text={`${detail.state}${detail.live ? "" : " (stale)"}`}
            variant={agentStateVariant(detail.state, detail.live)}
          />
          <CopyButton text={detail.session_id} label="Copy ID" />
        </div>
      </div>

      <dl
        class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-[14px] gap-y-1.5 text-[13px] m-0 max-md:grid-cols-1 max-md:gap-x-0 max-md:gap-y-0.5"
      >
        <dt
          class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
        >
          Session ID
        </dt>
        <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">{detail.session_id}</dd>
        <dt
          class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
        >
          Device / Backend
        </dt>
        <dd class="text-text min-w-0 wrap-anywhere break-words m-0">
          {`${detail.device || ""} · ${detail.harness || ""}:${detail.backend || ""}${detail.pid ? ` (pid ${detail.pid})` : ""}`}
        </dd>
        <dt
          class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
        >
          Repo / Branch
        </dt>
        <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">
          {detail.repo ? `${detail.repo}${detail.branch ? `@${detail.branch}` : ""}` : "-"}
        </dd>
        <dt
          class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
        >
          Working Dir
        </dt>
        <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">{detail.cwd || "-"}</dd>
        {#if detail.close_reason}
          <dt
            class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
          >
            Close Reason
          </dt>
          <dd class="text-text min-w-0 wrap-anywhere break-words m-0 font-mono text-xs">{detail.close_reason}</dd>
        {/if}
        <dt
          class="text-text-soft font-medium whitespace-nowrap max-md:mt-1.5 max-md:first:mt-0 max-md:text-[11px] max-md:uppercase max-md:tracking-[0.03em]"
        >
          Updated
        </dt>
        <dd class="text-text min-w-0 wrap-anywhere break-words m-0">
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
      <div
        class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
      >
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
          <div
            class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text mt-1"
          >
            {lp.last_error}
          </div>
        {/if}
        {#if lp.recent_text}
          <pre
            class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-1"
          >{lp.recent_text}</pre>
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

    <div
      class="flex flex-wrap gap-1.5 mb-4 border-b border-border-subtle pb-2 max-md:flex-nowrap max-md:overflow-x-auto max-md:gap-1 max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden"
      role="tablist"
    >
      {#each [
        ["digest", "TurnDigest"],
        ["followup", "Follow-Up"],
        ["artifacts", `Artifacts (${artifacts.length})`],
        ["events", `Events (${events.length})`],
        ["notes", `Notes (${notes.length})`],
      ] as const as [id, label]}
        <button
          type="button"
          role="tab"
          data-tab={id}
          aria-selected={modalTab === id ? "true" : "false"}
          class={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap ${
            modalTab === id
              ? "bg-accent-soft text-accent-text border-accent/28 font-semibold"
              : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface-alt hover:text-text"
          }`}
          onclick={() => {
            modalTab = id;
          }}
        >
          {label}
        </button>
      {/each}
    </div>

    <div class="flex flex-col gap-3 min-w-0">
      {#if modalTab === "digest"}
        {@const d = detail.last_digest}
        <div
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
        >
          <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">
            {d ? `Last Turn (#${d.turn_number}, stop=${d.stop_reason || "-"})` : "Last TurnDigest"}
          </h3>
          {#if !d}
            <div class="text-text-soft text-xs">{detail.summary || "No TurnDigest captured yet."}</div>
          {:else}
            {#if d.user_prompt}
              <div class="text-xs text-text-soft mb-1">{`Prompt: ${d.user_prompt}`}</div>
            {/if}
            {#if d.final_assistant}
              <pre
                class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-1"
              >{d.final_assistant}</pre>
            {/if}
            {#if d.git_diff_stat || detail.git_diff_stat}
              <pre
                class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-2"
              >{d.git_diff_stat || detail.git_diff_stat}</pre>
            {/if}
          {/if}
        </div>
        {#if detail.git_status}
          <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
            <summary class="cursor-pointer font-semibold text-[13px] text-text">Git Status</summary>
            <pre
              class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-2"
            >{detail.git_status}</pre>
          </details>
        {/if}
      {:else if modalTab === "followup"}
        <div
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
        >
          <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">Send Capability-Checked Follow-Up</h3>
          <AgentFollowUpForm
            target={detail}
            sessionObj={detail}
            onSent={() => {
              void onChanged?.();
            }}
          />
        </div>
      {:else if modalTab === "artifacts"}
        <div
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Indexed Artifacts &amp; On-Demand Reads</h3>
            <div class="flex flex-wrap items-center gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => readRemoteArtifact("kind=git_diff")}>
                Git Diff
              </button>
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => readRemoteArtifact("kind=transcript&final_only=1")}
              >
                Final Reply
              </button>
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => readRemoteArtifact("kind=transcript&last_n=12")}
              >
                Transcript (Last 12)
              </button>
            </div>
          </div>

          {#if artifacts.length === 0}
            <div class="text-text-soft text-xs">No indexed artifact files yet.</div>
          {:else}
            {#each artifacts as a (`${a.kind}:${a.path}`)}
              <div class="flex flex-wrap items-center justify-between gap-1.5 mt-1">
                <span class="font-mono text-xs">{`[${a.kind}] ${a.path} (${a.size_bytes}B)`}</span>
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => readRemoteArtifact(`kind=artifact&path=${encodeURIComponent(a.path)}`)}
                >
                  Read
                </button>
              </div>
            {/each}
          {/if}
        </div>

        <div>
          {#if artifactLoading}
            <div class="text-text-soft text-xs">Reading from fleet node…</div>
          {:else if artifactError}
            <CapErrorBanner error={artifactError} />
          {:else if artifactContent !== null}
            <pre
              class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0"
            >{artifactContent}</pre>
          {/if}
        </div>
      {:else if modalTab === "events"}
        <div
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
        >
          <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">Filtered ACP Events</h3>
          {#if events.length === 0}
            <div class="text-text-soft text-xs">No filtered events recorded yet.</div>
          {:else}
            {#each events as ev}
              <div
                class="px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface shadow-card mb-2 last:mb-0"
              >
                <div class="flex flex-wrap items-center justify-between gap-1.5 text-xs text-text-soft mb-1.5">
                  <Badge text={ev.kind} variant="info" />
                  <span>{relTime(ev.created_at)}</span>
                </div>
                <div class="whitespace-pre-wrap break-words text-xs font-mono">{ev.summary}</div>
              </div>
            {/each}
          {/if}
        </div>
      {:else}
        <div
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3"
        >
          <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">Shared Session Notes</h3>
          <form class="flex flex-wrap items-center gap-1.5 mb-2" onsubmit={handleAddNote}>
            <input
              type="text"
              class="flex-[1_1_200px] min-w-0"
              placeholder="Add shared session note (does not wake agent)…"
              bind:value={noteBody}
              oninput={syncEditingFlag}
            />
            <button type="submit" class="btn btn-sm btn-primary" disabled={addingNote}>Add Note</button>
          </form>
          {#if notes.length === 0}
            <div class="text-text-soft text-xs">No notes attached yet.</div>
          {:else}
            {#each notes as n}
              <div
                class="px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface shadow-card mb-2 last:mb-0"
              >
                <div class="flex flex-wrap items-center justify-between gap-1.5 text-xs text-text-soft mb-1.5">
                  <strong>{n.author}</strong>
                  <span>{relTime(n.created_at)}</span>
                </div>
                <div class="whitespace-pre-wrap break-words text-[13px]">{n.body}</div>
              </div>
            {/each}
          {/if}
        </div>
      {/if}
    </div>
  </div>
{/if}
