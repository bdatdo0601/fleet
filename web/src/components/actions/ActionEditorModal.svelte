<script lang="ts">
  import {
    type ActionEditorDraft,
    actionToEditorDraft,
    buildActionSavePayload,
    type ComposerActionRecord,
    createEmptyActionDraft,
    saveCustomAction,
  } from "../../lib/chat/actionLibrary";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import { INPUT_CLS, SELECT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    existing?: ComposerActionRecord | null;
    cloneSource?: ComposerActionRecord | null;
    onSaved?: () => void | Promise<void>;
  }

  let { existing = null, cloneSource = null, onSaved }: Props = $props();

  const isEditing = $derived(Boolean(existing));
  let draft = $state<ActionEditorDraft>(createEmptyActionDraft());
  let saving = $state(false);
  let formError = $state("");

  $effect(() => {
    if (existing) {
      draft = actionToEditorDraft(existing, false);
    } else if (cloneSource) {
      draft = actionToEditorDraft(cloneSource, true);
    } else {
      draft = createEmptyActionDraft();
    }

    formError = "";
  });

  const targetRefPlaceholder = $derived(
    draft.target_kind === "custom_tool"
      ? "custom.my_tool"
      : draft.target_kind === "builtin"
        ? "reminder_create"
        : draft.target_kind === "client"
          ? "/tidy or open_schedules"
          : "mcp.server.tool_name"
  );

  async function submitAction() {
    if (saving) {
      return;
    }

    const { payload, error } = buildActionSavePayload(draft);

    if (!payload) {
      formError = error;

      return;
    }

    saving = true;
    formError = "";

    try {
      const saved = await saveCustomAction(String(payload.id || draft.id), payload);
      appStore.toast(`Saved action ${saved.id}`, "ok");
      appStore.closeModal();

      if (onSaved) {
        await onSaved();
      }
    } catch (err) {
      formError = readErrorMessage(err, "Failed to save action");
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  {#if formError}
    <AlertBanner variant="danger" role="alert">{formError}</AlertBanner>
  {/if}

  <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
    <Field label="Action ID" hint={"Lowercase slug matching ^[a-z0-9][a-z0-9._-]{1,79}$"}>
      {#snippet children(id)}
        <input
          {id}
          type="text"
          class={INPUT_CLS}
          disabled={isEditing}
          placeholder="custom.log_weight"
          bind:value={draft.id}
        />
      {/snippet}
    </Field>

    <Field label="Chip Label" hint="Shown on the composer pill when Jev matches">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          class={INPUT_CLS}
          placeholder="Log weight"
          bind:value={draft.label}
        />
      {/snippet}
    </Field>
  </div>

  <Field label="Description">
    {#snippet children(id)}
      <input
        {id}
        type="text"
        class={INPUT_CLS}
        placeholder="Record a quick weight measurement to your tracker"
        bind:value={draft.description}
      />
    {/snippet}
  </Field>

  <Field label="Intent Trigger" hint="Evaluated by Stage 1 Jev against the user draft">
    {#snippet children(id)}
      <textarea
        {id}
        rows={2}
        class={`${TEXTAREA_CLS} w-full resize-y`}
        placeholder="User wants to log body weight or record a scale reading"
        bind:value={draft.trigger}
      ></textarea>
    {/snippet}
  </Field>

  <Field label="Sample Utterances (one per line)" hint="Indexed by SQLite FTS5 and embeddings for fast narrowing">
    {#snippet children(id)}
      <textarea
        {id}
        rows={3}
        class={`${TEXTAREA_CLS} w-full resize-y`}
        placeholder={"log weight 172 lb\nweigh in 78 kg"}
        bind:value={draft.examples_text}
      ></textarea>
    {/snippet}
  </Field>

  <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
    <Field label="Target Kind">
      {#snippet children(id)}
        <select {id} class={SELECT_CLS} bind:value={draft.target_kind}>
          <option value="mcp">MCP Tool (mcp)</option>
          <option value="custom_tool">Custom Tool (custom_tool)</option>
          <option value="builtin">Built-in (builtin)</option>
          <option value="client">Client Command (client)</option>
        </select>
      {/snippet}
    </Field>

    <Field label="Target Ref">
      {#snippet children(id)}
        <input
          {id}
          type="text"
          class={`${INPUT_CLS} font-mono text-[12px]`}
          placeholder={targetRefPlaceholder}
          bind:value={draft.target_ref}
        />
      {/snippet}
    </Field>

    <Field label="Execution Policy">
      {#snippet children(id)}
        <select {id} class={SELECT_CLS} bind:value={draft.execution_policy}>
          <option value="confirm">Confirm (ask before Stage 3)</option>
          <option value="auto">Auto (submit immediately when valid)</option>
          <option value="form">Form (always open form popover)</option>
        </select>
      {/snippet}
    </Field>

    <Field label="Transcript Mode">
      {#snippet children(id)}
        <select {id} class={SELECT_CLS} bind:value={draft.transcript_mode}>
          <option value="compact_log">Compact chat log (compact_log)</option>
          <option value="silent_toast">Silent toast only (silent_toast)</option>
        </select>
      {/snippet}
    </Field>
  </div>

  <label class="inline-flex items-center gap-2 text-[13px] font-medium text-text cursor-pointer">
    <input type="checkbox" bind:checked={draft.enabled} />
    <span>Enable this action in live composer matching</span>
  </label>

  <details class="rounded-[10px] border border-border-subtle bg-surface-alt px-3 py-2.5">
    <summary class="cursor-pointer text-xs font-semibold text-text">
      Preconditions (when)
    </summary>
    <div class="mt-2.5 grid gap-2.5">
      <div class="grid grid-cols-1 gap-2 sm:grid-cols-2 text-xs text-text">
        <label class="inline-flex items-center gap-2 cursor-pointer">
          <input type="checkbox" bind:checked={draft.requires_focused_topic} />
          <span>Requires focused topic</span>
        </label>
        <label class="inline-flex items-center gap-2 cursor-pointer">
          <input type="checkbox" bind:checked={draft.requires_ongoing_topics} />
          <span>Requires ongoing topics</span>
        </label>
        <label class="inline-flex items-center gap-2 cursor-pointer">
          <input type="checkbox" bind:checked={draft.requires_active_run} />
          <span>Requires active run</span>
        </label>
        <label class="inline-flex items-center gap-2 cursor-pointer">
          <input type="checkbox" bind:checked={draft.requires_live_peers} />
          <span>Requires live peer sessions</span>
        </label>
        <label class="inline-flex items-center gap-2 cursor-pointer">
          <input type="checkbox" bind:checked={draft.requires_online_devices} />
          <span>Requires online devices</span>
        </label>
      </div>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field label="Minimum Ongoing Topics">
          {#snippet children(id)}
            <input {id} type="number" min="0" class={INPUT_CLS} bind:value={draft.min_ongoing_topics} />
          {/snippet}
        </Field>
        <Field label="Allowed Channels (comma-separated)">
          {#snippet children(id)}
            <input {id} type="text" class={INPUT_CLS} placeholder="general, work" bind:value={draft.channels_csv} />
          {/snippet}
        </Field>
      </div>
    </div>
  </details>

  <details class="rounded-[10px] border border-border-subtle bg-surface-alt px-3 py-2.5" open={Boolean(draft.input_schema_json || draft.extract_fields_json || draft.ui_dsl)}>
    <summary class="cursor-pointer text-xs font-semibold text-text">
      Inputs Schema, Clairic Extraction &amp; Embedded A2UI Form
    </summary>
    <div class="mt-2.5 flex flex-col gap-3">
      <Field label="Input JSON Schema (optional)">
        {#snippet children(id)}
          <textarea
            {id}
            rows={4}
            class={`${TEXTAREA_CLS} w-full font-mono text-[12px] resize-y`}
            placeholder={'{"type":"object","properties":{"title":{"type":"string","title":"Title"}},"required":["title"]}'}
            bind:value={draft.input_schema_json}
          ></textarea>
        {/snippet}
      </Field>

      <Field label="Clairic Extract Fields JSON (optional)">
        {#snippet children(id)}
          <textarea
            {id}
            rows={3}
            class={`${TEXTAREA_CLS} w-full font-mono text-[12px] resize-y`}
            placeholder={'{"title":{"type":"text","instructions":"Item to log"}}'}
            bind:value={draft.extract_fields_json}
          ></textarea>
        {/snippet}
      </Field>

      <Field label="A2UI Express DSL Form (optional)">
        {#snippet children(id)}
          <textarea
            {id}
            rows={3}
            class={`${TEXTAREA_CLS} w-full font-mono text-[12px] resize-y`}
            placeholder={'Form("", [TextField("title", "Title")], submit="Save", action="submit_action")'}
            bind:value={draft.ui_dsl}
            onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void submitAction())}
          ></textarea>
        {/snippet}
      </Field>
    </div>
  </details>

  <div class="flex flex-wrap items-center gap-2 pt-1">
    <button
      type="button"
      class="btn btn-primary"
      disabled={saving}
      onclick={() => void submitAction()}
    >
      {saving ? "Saving…" : isEditing ? "Save Action" : "Create Action"}
    </button>
    <button type="button" class="btn" disabled={saving} onclick={() => appStore.closeModal()}>
      Cancel
    </button>
  </div>
</div>
