<script lang="ts">
  import { SETTINGS_GRID_CLS, type SettingsDraft } from "../../../lib/chat/settings";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Field from "../../Field.svelte";
  import SettingsToggleCard from "./SettingsToggleCard.svelte";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
  }

  let { active, draft = $bindable() }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Cloud Models &amp; Memory</h4>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Default Chat Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.default_chat} />{/snippet}
      </Field>
      <Field label="Fast Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.fast} />{/snippet}
      </Field>
      <Field label="Frontier Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.frontier} />{/snippet}
      </Field>
      <Field label="Decision Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.decision} />{/snippet}
      </Field>
      <Field label="Extraction Model (off = Fast)">
        {#snippet children(id)}<input {id} type="text" placeholder="cloudflare/clairic" bind:value={draft.models.extraction} />{/snippet}
      </Field>
      <Field label="Memory &amp; Compaction Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.observer} />{/snippet}
      </Field>
      <Field label="Memory Reflector Model">
        {#snippet children(id)}<input {id} type="text" bind:value={draft.models.reflector} />{/snippet}
      </Field>
      <Field label="UI Subagent Model (blank = Fast)">
        {#snippet children(id)}<input {id} type="text" placeholder="e.g. local/gemma4:e2b" bind:value={draft.models.ui} />{/snippet}
      </Field>
      <Field label="Idle Extraction Flush (mins, 0=off)">
        {#snippet children(id)}<input {id} type="number" min="0" bind:value={draft.observer_idle_minutes} />{/snippet}
      </Field>
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Frontier Auto-Routing &amp; Topic Grants</h4>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Routing Mode">
        {#snippet children(id)}
          <select {id} bind:value={draft.routing.mode}>
            <option value="hybrid">Hybrid (Auto + 1-tap Retry + HITL)</option>
            <option value="gate">HITL Gate Only (Complex asks first)</option>
            <option value="auto">Unattended Auto (No HITL)</option>
            <option value="off">Off (Always Default Chat Model)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Topic Grant Max Turns">
        {#snippet children(id)}<input {id} type="number" min="1" max="50" bind:value={draft.routing.grant_max_turns} />{/snippet}
      </Field>
      <Field label="Topic Grant Budget ($)">
        {#snippet children(id)}<input {id} type="number" step="0.05" min="0.05" bind:value={draft.routing.grant_max_cost_usd} />{/snippet}
      </Field>
      <Field label="Topic Grant Idle Timeout (mins)">
        {#snippet children(id)}<input {id} type="number" min="1" max="240" bind:value={draft.routing.grant_idle_minutes} />{/snippet}
      </Field>
      <Field label="Daily Spend Soft Cap ($, 0=off)">
        {#snippet children(id)}<input {id} type="number" step="0.25" min="0" bind:value={draft.routing.daily_soft_cap_usd} />{/snippet}
      </Field>
      <Field label="Topic Auto-Archive Idle (mins, 0=off)">
        {#snippet children(id)}<input {id} type="number" min="0" max="10080" bind:value={draft.topics.auto_archive_minutes} />{/snippet}
      </Field>
    </div>
  </section>

  <SettingsToggleCard
    title="Local LLM (Ollama / MLX)"
    description="Routing for local/<model> alias & private Memory/Compaction"
    bind:checked={draft.local_llm.enabled}
  >
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Base URL">
        {#snippet children(id)}<input {id} type="text" placeholder="http://127.0.0.1:11434/v1" bind:value={draft.local_llm.base_url} />{/snippet}
      </Field>
      <Field label="Default Model">
        {#snippet children(id)}<input {id} type="text" placeholder="qwen3:8b" bind:value={draft.local_llm.model} />{/snippet}
      </Field>
      <Field label="Keep Alive">
        {#snippet children(id)}<input {id} type="text" placeholder="2m" bind:value={draft.local_llm.keep_alive} />{/snippet}
      </Field>
      <Field label="Num Context (tokens)">
        {#snippet children(id)}<input {id} type="number" min="2048" max="65536" step="1024" bind:value={draft.local_llm.num_ctx} />{/snippet}
      </Field>
    </div>
  </SettingsToggleCard>

  <SettingsToggleCard
    title="Vault Semantic Search (Embeddings)"
    description="Hybrid FTS5 + cosine vector search for the assistant vault"
    bind:checked={draft.embeddings.enabled}
  >
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Provider">
        {#snippet children(id)}
          <select {id} bind:value={draft.embeddings.provider}>
            <option value="ollama">ollama</option>
            <option value="openai">openai</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Base URL">
        {#snippet children(id)}<input {id} type="text" placeholder="http://127.0.0.1:11434" bind:value={draft.embeddings.base_url} />{/snippet}
      </Field>
      <Field label="Model">
        {#snippet children(id)}<input {id} type="text" placeholder="nomic-embed-text" bind:value={draft.embeddings.model} />{/snippet}
      </Field>
      <Field label="Keep Alive">
        {#snippet children(id)}<input {id} type="text" placeholder="5m" bind:value={draft.embeddings.keep_alive} />{/snippet}
      </Field>
    </div>
  </SettingsToggleCard>

  <SettingsToggleCard
    title="Local Voice Transcription (Whisper)"
    description="Local whisper-cli + ffmpeg transcription"
    bind:checked={draft.transcribe.enabled}
  >
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.transcribe.auto_transcribe} />
      <span>Auto-transcribe uploaded voice/audio attachments on arrival</span>
    </label>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Whisper Model Path (optional auto-detect)">
        {#snippet children(id)}<input {id} type="text" placeholder="~/.fleet/models/ggml-small.en.bin" bind:value={draft.transcribe.model_path} />{/snippet}
      </Field>
      <Field label="Language (auto or ISO code)">
        {#snippet children(id)}<input {id} type="text" placeholder="auto" bind:value={draft.transcribe.language} />{/snippet}
      </Field>
    </div>
  </SettingsToggleCard>
</div>
