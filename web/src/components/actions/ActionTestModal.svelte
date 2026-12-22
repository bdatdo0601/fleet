<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    type ActionTestResponse,
    type ComposerActionRecord,
    runComposerActionTest,
  } from "../../lib/chat/actionLibrary";
  import {
    type ComposerActionPrepareResponse,
    prepareComposerAction,
  } from "../../lib/chat/composerActionTypes";
  import { type JsonObject, readErrorMessage } from "../../lib/decode";
  import { INPUT_CLS, SELECT_CLS, TEXTAREA_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import ChatA2UISurface from "../chat/ChatA2UISurface.svelte";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import KeyValueList from "../ui/KeyValueList.svelte";
  import SubTabs from "../ui/SubTabs.svelte";

  interface Props {
    action: ComposerActionRecord;
    onClone?: (act: ComposerActionRecord) => void;
  }

  let { action, onClone }: Props = $props();

  let activeTab = $state<"test" | "preview" | "definition">("test");
  let utterancesText = $state("");
  let testChannel = $state("general");

  let channelOptions = $state<{ id: string; title?: string }[]>([
    { id: "general", title: "general" },
  ]);

  let runningTest = $state(false);
  let testError = $state("");
  let testResult = $state<ActionTestResponse | null>(null);

  let previewDraft = $state("");
  let previewLoading = $state(false);
  let previewError = $state("");
  let previewResp = $state<ComposerActionPrepareResponse | null>(null);
  let capturedSubmit = $state<JsonObject | null>(null);

  onMount(() => {
    const ctrl = new AbortController();

    async function loadChannels() {
      try {
        const res = await api<{ channels?: { id: string; title?: string }[] }>(
          "GET",
          "/v1/assistant/channels",
          undefined,
          { signal: ctrl.signal }
        );

        const writable = (res.channels || []).filter((c) => c.id && c.id !== "events");

        if (writable.length > 0) {
          channelOptions = writable;
        }
      } catch {
        channelOptions = [{ id: "general", title: "general" }];
      }
    }

    void loadChannels();

    return () => {
      ctrl.abort();
    };
  });

  $effect(() => {
    const initialSamples =
      action.examples && action.examples.length > 0 ? action.examples : [action.label];

    utterancesText = initialSamples.join("\n");
    previewDraft = initialSamples[0] || action.label;
    testResult = null;
    testError = "";
    previewResp = null;
    previewError = "";
    capturedSubmit = null;
  });

  const modalTabs = [
    { id: "test" as const, label: "Dry-Run Test" },
    { id: "preview" as const, label: "Form Preview" },
    { id: "definition" as const, label: "Definition" },
  ];

  async function executeDryRun() {
    if (runningTest) {
      return;
    }

    const lines = utterancesText
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean);

    if (lines.length === 0) {
      testError = "Enter at least one sample utterance.";

      return;
    }

    runningTest = true;
    testError = "";

    try {
      testResult = await runComposerActionTest(action.id, lines, testChannel.trim() || "general");
    } catch (err) {
      testError = readErrorMessage(err, "Failed to run dry-run test");
    } finally {
      runningTest = false;
    }
  }

  async function loadFormPreview() {
    if (previewLoading) {
      return;
    }

    previewLoading = true;
    previewError = "";
    capturedSubmit = null;

    try {
      previewResp = await prepareComposerAction({
        action_id: action.id,
        channel: testChannel.trim() || "general",
        content: previewDraft.trim() || action.label,
      });
    } catch (err) {
      previewError = readErrorMessage(err, "Failed to prepare form preview");
    } finally {
      previewLoading = false;
    }
  }

  const defItems = $derived([
    { label: "Action ID", value: action.id, mono: true },
    {
      label: "Source",
      value: action.plugin_name ? `plugin:${action.plugin_name}` : action.source,
    },
    { label: "Status", value: action.enabled ? "Enabled" : "Disabled" },
    { label: "Target", value: `${action.target_kind}:${action.target_ref}`, mono: true },
    { label: "Policy", value: action.execution_policy },
    { label: "Transcript", value: action.transcript_mode },
    { label: "SHA-256", value: action.content_sha256 || "-", mono: true },
    { label: "Updated", value: action.updated_at || "-" },
  ]);
</script>

<div class="flex flex-col gap-3 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <SubTabs
      tabs={modalTabs}
      active={activeTab}
      ariaLabel="Inspect action tabs"
      className="mb-0 border-b-0 pb-0"
      onSelect={(next) => { activeTab = next; }}
    />
    {#if onClone}
      <button type="button" class="btn btn-sm" onclick={() => onClone(action)}>
        Clone as Custom
      </button>
    {/if}
  </div>

  {#if activeTab === "test"}
    <div class="flex flex-col gap-3">
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-[minmax(0,1fr)_140px]">
        <Field label="Sample Utterances (one per line)">
          {#snippet children(id)}
            <textarea
              {id}
              rows={3}
              class={`${TEXTAREA_CLS} w-full resize-y`}
              bind:value={utterancesText}
            ></textarea>
          {/snippet}
        </Field>
        <Field label="Channel">
          {#snippet children(id)}
            <select {id} class={SELECT_CLS} bind:value={testChannel}>
              {#each channelOptions as ch (ch.id)}
                <option value={ch.id}>{ch.id}</option>
              {/each}
            </select>
          {/snippet}
        </Field>
      </div>

      <div>
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={runningTest}
          onclick={() => void executeDryRun()}
        >
          {runningTest ? "Running Test…" : "Run Dry-Run Test"}
        </button>
      </div>

      {#if testError}
        <AlertBanner variant="danger" role="alert">{testError}</AlertBanner>
      {/if}

      {#if testResult}
        <AlertBanner variant={testResult.all_passed ? "ok" : "warn"} role="status">
          <span>
            {testResult.all_passed
              ? "All test utterances retrieved, matched by Stage 1, and compiled UI."
              : "Some utterances did not match or failed validation."}
          </span>
        </AlertBanner>

        <div class="flex flex-col gap-2">
          {#each testResult.cases as tc (tc.utterance)}
            <div class="rounded-[10px] border border-border-subtle bg-surface-alt p-3 grid gap-1.5">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-xs font-semibold text-text">"{tc.utterance}"</span>
                <div class="flex flex-wrap items-center gap-1">
                  <Badge text={tc.retrieved_top ? "Retrieved" : "Missed Top-12"} variant={tc.retrieved_top ? "ok" : "danger"} />
                  <Badge
                    text={tc.stage1_passed ? `Jev Match (${Math.round((tc.matched_confidence || 0) * 100)}%)` : `Jev: ${tc.matched_action_id || "none"}`}
                    variant={tc.stage1_passed ? "ok" : "warn"}
                  />
                  <Badge text={tc.ui_compiled ? "UI OK" : "UI Err"} variant={tc.ui_compiled ? "ok" : "danger"} />
                </div>
              </div>
              {#if tc.extracted_args && Object.keys(tc.extracted_args).length > 0}
                <pre class="m-0 font-mono text-[11px] bg-code-bg rounded p-2 overflow-x-auto">{JSON.stringify(tc.extracted_args, null, 2)}</pre>
              {/if}
              {#if tc.missing_fields && tc.missing_fields.length > 0}
                <div class="text-xs text-text-muted">Missing fields: {tc.missing_fields.join(", ")}</div>
              {/if}
              {#if tc.validation_errors && tc.validation_errors.length > 0}
                <div class="text-xs text-danger-text">{tc.validation_errors.join("; ")}</div>
              {/if}
              {#if tc.error}
                <div class="text-xs text-danger-text">{tc.error}</div>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {:else if activeTab === "preview"}
    <div class="flex flex-col gap-3">
      <div class="flex flex-wrap items-end gap-2">
        <div class="flex-1 min-w-[200px]">
          <Field label="Draft Message to Extract">
            {#snippet children(id)}
              <input {id} type="text" class={`${INPUT_CLS} w-full`} bind:value={previewDraft} />
            {/snippet}
          </Field>
        </div>
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={previewLoading}
          onclick={() => void loadFormPreview()}
        >
          {previewLoading ? "Preparing…" : "Preview Form"}
        </button>
      </div>

      {#if previewError}
        <AlertBanner variant="danger" role="alert">{previewError}</AlertBanner>
      {/if}

      {#if previewResp?.ui_surface?.data}
        <div class="rounded-[10px] border border-border-strong bg-surface p-3 grid gap-2">
          <div class="flex flex-wrap items-center gap-1.5 text-xs text-text-muted">
            <Badge text={previewResp.ready ? "Ready" : "Needs Input"} variant={previewResp.ready ? "ok" : "warn"} />
            {#if previewResp.requires_confirm}
              <Badge text="Requires Confirm" variant="info" />
            {/if}
            {#if previewResp.missing_fields && previewResp.missing_fields.length > 0}
              <span>Missing: {previewResp.missing_fields.join(", ")}</span>
            {/if}
          </div>
          <ChatA2UISurface
            embedded={true}
            surfaceData={previewResp.ui_surface.data}
            onSubmitData={(_eventName, data) => {
              capturedSubmit = data;
            }}
          />
        </div>
        {#if capturedSubmit}
          <AlertBanner variant="ok" role="status">
            <span>Captured form payload (dry-run preview):</span>
          </AlertBanner>
          <pre class="m-0 font-mono text-[11px] bg-code-bg border border-border rounded p-2.5 overflow-x-auto">{JSON.stringify(capturedSubmit, null, 2)}</pre>
        {/if}
      {:else if previewResp}
        <AlertBanner variant="info" role="status">No A2UI form surface was returned for this action.</AlertBanner>
      {/if}
    </div>
  {:else}
    <div class="flex flex-col gap-3">
      <KeyValueList items={defItems} />
      <div class="grid gap-2">
        <div class="text-xs font-semibold text-text-muted">Trigger</div>
        <div class="rounded-[8px] border border-border bg-surface-alt px-3 py-2 text-xs text-text">
          {action.trigger}
        </div>
      </div>
      {#if action.input_schema && Object.keys(action.input_schema).length > 0}
        <div class="grid gap-1">
          <div class="text-xs font-semibold text-text-muted">Input Schema</div>
          <pre class="m-0 font-mono text-[11.5px] bg-code-bg border border-border rounded-[6px] p-2.5 overflow-x-auto">{JSON.stringify(action.input_schema, null, 2)}</pre>
        </div>
      {/if}
      {#if action.extract_fields && Object.keys(action.extract_fields).length > 0}
        <div class="grid gap-1">
          <div class="text-xs font-semibold text-text-muted">Clairic Extract Fields</div>
          <pre class="m-0 font-mono text-[11.5px] bg-code-bg border border-border rounded-[6px] p-2.5 overflow-x-auto">{JSON.stringify(action.extract_fields, null, 2)}</pre>
        </div>
      {/if}
      {#if action.ui_dsl}
        <div class="grid gap-1">
          <div class="text-xs font-semibold text-text-muted">A2UI DSL</div>
          <pre class="m-0 font-mono text-[11.5px] bg-code-bg border border-border rounded-[6px] p-2.5 whitespace-pre-wrap break-words">{action.ui_dsl}</pre>
        </div>
      {/if}
    </div>
  {/if}
</div>
