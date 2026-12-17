<script lang="ts">
  import type { SettingsFormState } from "../../../lib/chat/settings";
  import Badge from "../../Badge.svelte";
  import Field from "../../Field.svelte";

  interface Props {
    active: boolean;
    form: SettingsFormState;
  }

  let { active, form = $bindable() }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Cloud Models &amp; Observer</h4>
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
      <Field label="Default Chat Model">
        {#snippet children(id)}
          <input {id} type="text" bind:value={form.defaultChatModel} />
        {/snippet}
      </Field>
      <Field label="Fast Model">
        {#snippet children(id)}
          <input {id} type="text" bind:value={form.fastModel} />
        {/snippet}
      </Field>
      <Field label="Frontier Model">
        {#snippet children(id)}
          <input {id} type="text" bind:value={form.frontierModel} />
        {/snippet}
      </Field>
      <Field label="Decision Model">
        {#snippet children(id)}
          <input {id} type="text" bind:value={form.decisionModel} />
        {/snippet}
      </Field>
      <Field label="Extraction Model (off = Fast)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="cloudflare/clairic" bind:value={form.extractionModel} />
        {/snippet}
      </Field>
      <Field label="Observer / Reflector Model">
        {#snippet children(id)}
          <input {id} type="text" bind:value={form.observerModel} />
        {/snippet}
      </Field>
      <Field label="UI Subagent Model (blank = Fast)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. local/gemma4:e2b" bind:value={form.uiModel} />
        {/snippet}
      </Field>
      <Field label="Observer Threshold (tokens)">
        {#snippet children(id)}
          <input {id} type="number" min="500" step="250" bind:value={form.observerThresholdTokens} />
        {/snippet}
      </Field>
      <Field label="Observer Idle Flush (mins, 0=off)">
        {#snippet children(id)}
          <input {id} type="number" min="0" bind:value={form.observerIdleMinutes} />
        {/snippet}
      </Field>
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Frontier Auto-Routing &amp; Topic Grants</h4>
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
      <Field label="Routing Mode">
        {#snippet children(id)}
          <select {id} bind:value={form.routingMode}>
            <option value="hybrid">Hybrid (Auto + 1-tap Retry + HITL)</option>
            <option value="gate">HITL Gate Only (Complex asks first)</option>
            <option value="auto">Unattended Auto (No HITL)</option>
            <option value="off">Off (Always Default Chat Model)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Topic Grant Max Turns">
        {#snippet children(id)}
          <input {id} type="number" min="1" max="50" bind:value={form.grantMaxTurns} />
        {/snippet}
      </Field>
      <Field label="Topic Grant Budget ($)">
        {#snippet children(id)}
          <input {id} type="number" step="0.05" min="0.05" bind:value={form.grantMaxCostUsd} />
        {/snippet}
      </Field>
      <Field label="Topic Grant Idle Timeout (mins)">
        {#snippet children(id)}
          <input {id} type="number" min="1" max="240" bind:value={form.grantIdleMinutes} />
        {/snippet}
      </Field>
      <Field label="Daily Spend Soft Cap ($, 0=off)">
        {#snippet children(id)}
          <input {id} type="number" step="0.25" min="0" bind:value={form.dailySoftCapUsd} />
        {/snippet}
      </Field>
      <Field label="Topic Auto-Archive Idle (mins, 0=off)">
        {#snippet children(id)}
          <input {id} type="number" min="0" max="10080" bind:value={form.topicAutoArchiveMinutes} />
        {/snippet}
      </Field>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.localEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Local LLM (Ollama / MLX)</strong>
          <div class="text-xs text-text-soft">
            Routing for local/&lt;model&gt; alias &amp; private Observer/Reflector
          </div>
        </div>
      </label>
      <Badge text={form.localEnabled ? "On" : "Off"} variant={form.localEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.localEnabled ? "" : " hidden"}`}>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Base URL">
          {#snippet children(id)}
            <input {id} type="text" placeholder="http://127.0.0.1:11434/v1" bind:value={form.localBaseUrl} />
          {/snippet}
        </Field>
        <Field label="Default Model">
          {#snippet children(id)}
            <input {id} type="text" placeholder="qwen3:8b" bind:value={form.localModel} />
          {/snippet}
        </Field>
        <Field label="Keep Alive">
          {#snippet children(id)}
            <input {id} type="text" placeholder="2m" bind:value={form.localKeepAlive} />
          {/snippet}
        </Field>
        <Field label="Num Context (tokens)">
          {#snippet children(id)}
            <input {id} type="number" min="2048" max="65536" step="1024" bind:value={form.localNumCtx} />
          {/snippet}
        </Field>
      </div>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.embedEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Vault Semantic Search (Embeddings)</strong>
          <div class="text-xs text-text-soft">Hybrid FTS5 + cosine vector search for the assistant vault</div>
        </div>
      </label>
      <Badge text={form.embedEnabled ? "On" : "Off"} variant={form.embedEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.embedEnabled ? "" : " hidden"}`}>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Provider">
          {#snippet children(id)}
            <select {id} bind:value={form.embedProvider}>
              <option value="ollama">ollama</option>
              <option value="openai">openai</option>
            </select>
          {/snippet}
        </Field>
        <Field label="Base URL">
          {#snippet children(id)}
            <input {id} type="text" placeholder="http://127.0.0.1:11434" bind:value={form.embedBaseUrl} />
          {/snippet}
        </Field>
        <Field label="Model">
          {#snippet children(id)}
            <input {id} type="text" placeholder="nomic-embed-text" bind:value={form.embedModel} />
          {/snippet}
        </Field>
        <Field label="Keep Alive">
          {#snippet children(id)}
            <input {id} type="text" placeholder="5m" bind:value={form.embedKeepAlive} />
          {/snippet}
        </Field>
      </div>
    </div>
  </section>

  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <div class="flex items-center justify-between gap-2.5">
      <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
        <input type="checkbox" bind:checked={form.transEnabled} />
        <div class="flex flex-col gap-[1px] min-w-0">
          <strong>Local Voice Transcription (Whisper)</strong>
          <div class="text-xs text-text-soft">Local whisper-cli + ffmpeg transcription</div>
        </div>
      </label>
      <Badge text={form.transEnabled ? "On" : "Off"} variant={form.transEnabled ? "ok" : "neutral"} />
    </div>
    <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${form.transEnabled ? "" : " hidden"}`}>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.transAutoTranscribe} />
        <span>Auto-transcribe uploaded voice/audio attachments on arrival</span>
      </label>
      <div
        class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
      >
        <Field label="Whisper Model Path (optional auto-detect)">
          {#snippet children(id)}
            <input
              {id}
              type="text"
              placeholder="~/.fleet/models/ggml-small.en.bin"
              bind:value={form.transModelPath}
            />
          {/snippet}
        </Field>
        <Field label="Language (auto or ISO code)">
          {#snippet children(id)}
            <input {id} type="text" placeholder="auto" bind:value={form.transLanguage} />
          {/snippet}
        </Field>
      </div>
    </div>
  </section>
</div>
