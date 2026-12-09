<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentArtifactEntry, AgentSession, AgentSessionNote } from "../../lib/types";
  import { CARD_CLS, CODE_PRE_CLS, subtabCls } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AgentFollowUpForm from "./AgentFollowUpForm.svelte";
  import CapErrorBanner from "./CapErrorBanner.svelte";

  export type InspectTab = "digest" | "followup" | "artifacts" | "events" | "notes";

  interface Props {
    detail: AgentSession;
    artifacts: AgentArtifactEntry[];
    modalTab: InspectTab;
    onNoteAdded: (note: AgentSessionNote) => void;
    onEditingNoteChange: (dirty: boolean) => void;
    onChanged?: () => void | Promise<void>;
  }

  let {
    detail,
    artifacts,
    modalTab = $bindable(),
    onNoteAdded,
    onEditingNoteChange,
    onChanged,
  }: Props = $props();

  let artifactLoading = $state(false);
  let artifactContent = $state<string | null>(null);
  let artifactError = $state<unknown>(null);

  let noteBody = $state("");
  let addingNote = $state(false);

  const events = $derived(detail.events || []);
  const notes = $derived(detail.notes || []);

  async function readRemoteArtifact(query: string) {
    artifactLoading = true;
    artifactContent = null;
    artifactError = null;

    try {
      const res = await api<{ content?: string }>(
        "GET",
        `/v1/sessions/${encodeURIComponent(detail.session_id)}/artifacts/read?${query}`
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

    if (addingNote) {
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
        { body }
      );

      onNoteAdded(res.note);
      noteBody = "";
      onEditingNoteChange(false);
      appStore.toast("Note added", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to add note", "error");
    } finally {
      addingNote = false;
    }
  }

  const itemCardCls =
    "px-3.5 py-3 border border-border-subtle rounded-[10px] bg-surface shadow-card mb-2 last:mb-0";
</script>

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
      class={subtabCls(modalTab === id)}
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
    <div class={CARD_CLS}>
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
          <pre class={`${CODE_PRE_CLS} mt-1`}>{d.final_assistant}</pre>
        {/if}
        {#if d.git_diff_stat || detail.git_diff_stat}
          <pre class={`${CODE_PRE_CLS} mt-2`}>{d.git_diff_stat || detail.git_diff_stat}</pre>
        {/if}
      {/if}
    </div>
    {#if detail.git_status}
      <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
        <summary class="cursor-pointer font-semibold text-[13px] text-text">Git Status</summary>
        <pre class={`${CODE_PRE_CLS} mt-2`}>{detail.git_status}</pre>
      </details>
    {/if}
  {:else if modalTab === "followup"}
    <div class={CARD_CLS}>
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
    <div class={CARD_CLS}>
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
        <pre class={CODE_PRE_CLS}>{artifactContent}</pre>
      {/if}
    </div>
  {:else if modalTab === "events"}
    <div class={CARD_CLS}>
      <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">Filtered ACP Events</h3>
      {#if events.length === 0}
        <div class="text-text-soft text-xs">No filtered events recorded yet.</div>
      {:else}
        {#each events as ev}
          <div class={itemCardCls}>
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
    <div class={CARD_CLS}>
      <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">Shared Session Notes</h3>
      <form class="flex flex-wrap items-center gap-1.5 mb-2" onsubmit={handleAddNote}>
        <input
          type="text"
          class="flex-[1_1_200px] min-w-0"
          placeholder="Add shared session note (does not wake agent)…"
          bind:value={noteBody}
          oninput={() => onEditingNoteChange(Boolean(noteBody.trim()))}
        />
        <button type="submit" class="btn btn-sm btn-primary" disabled={addingNote}>Add Note</button>
      </form>
      {#if notes.length === 0}
        <div class="text-text-soft text-xs">No notes attached yet.</div>
      {:else}
        {#each notes as n}
          <div class={itemCardCls}>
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
