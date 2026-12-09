<script lang="ts">
  import type { AssistantConfig, SettingsFormState } from "../../../lib/chat/settings";
  import Field from "../../Field.svelte";
  import { clearCachedServerLocationAction, testOpenRouterAction } from "./settingsActions";

  interface Props {
    active: boolean;
    cfg: AssistantConfig;
    form: SettingsFormState;
    onNavigateTo: (hash: string) => void;
  }

  let { active, cfg, form = $bindable(), onNavigateTo }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card min-w-0">
    <h4 class="m-0 text-[14px] font-semibold text-text mb-2">Core Assistant</h4>
    <div class="flex flex-col gap-1.5 min-w-0">
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.enabled} />
        <span>Enable always-on scheduler &amp; heartbeat</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.zdr} />
        <span>Enforce OpenRouter Zero Data Retention (ZDR)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={form.autoApprove} />
        <span>Auto-approve all tool calls &amp; frontier escalations (bypass HITL)</span>
      </label>
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">API &amp; Heartbeat</h4>
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
      <Field label="OpenRouter API Key (blank = keep current)">
        {#snippet children(id)}
          <input
            {id}
            type="password"
            placeholder={cfg.api_key_hint ? `Current: ${cfg.api_key_hint}` : "sk-or-v1-..."}
            bind:value={form.apiKey}
          />
        {/snippet}
      </Field>
      <Field label="Heartbeat Interval (mins, 0=off)">
        {#snippet children(id)}
          <input {id} type="number" min="0" bind:value={form.heartbeatIntervalMinutes} />
        {/snippet}
      </Field>
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void testOpenRouterAction()}>
        Test Connection
      </button>
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Primary Obsidian Vault</h4>
    <Field label="Obsidian Vault Path on Lighthouse" hint={`Active: ${cfg.effective_vault_path || ""}`}>
      {#snippet children(id)}
        <input
          {id}
          type="text"
          placeholder={cfg.effective_vault_path || ""}
          bind:value={form.vaultPath}
        />
      {/snippet}
    </Field>
    <Field label="Primary Vault Exposure (MCP Profile)">
      {#snippet children(id)}
        <select {id} bind:value={form.vaultExposure}>
          <option value="assistant_only">assistant_only (default)</option>
          <option value="personal_devices">personal_devices (personal MCP profile)</option>
        </select>
      {/snippet}
    </Field>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#skills/memory")}>
        Open Observational Memory
      </button>
    </div>
  </section>

  <section
    class="bg-surface border border-border-subtle rounded-[12px] px-[15px] py-[13px] shadow-card flex flex-col gap-3 min-w-0"
  >
    <h4 class="m-0 text-[14px] font-semibold text-text">Location &amp; Travel Defaults</h4>
    <div class="text-xs text-text-soft">
      Location sharing is opt-in per device. Used by Maps, Flights, and personal MCP tools.
    </div>
    <div
      class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-3 gap-y-2.5 min-w-0 [&>*]:min-w-0"
    >
      <Field label="Precision">
        {#snippet children(id)}
          <select {id} bind:value={form.locPrecision}>
            <option value="coarse">Coarse (~1 km, recommended)</option>
            <option value="exact">Exact (~11 m)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Cache TTL (minutes)">
        {#snippet children(id)}
          <input {id} type="number" min="5" max="10080" bind:value={form.locTtlMinutes} />
        {/snippet}
      </Field>
      <Field label="Home City / Label (fallback)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. Boston, MA" bind:value={form.locHomeLabel} />
        {/snippet}
      </Field>
      <Field label="Home Airports (IATA/ICAO, comma-separated)">
        {#snippet children(id)}
          <input
            {id}
            type="text"
            placeholder="e.g. BOS or SFO, OAK, SJC"
            bind:value={form.locHomeAirports}
          />
        {/snippet}
      </Field>
      <Field label="Default Timezone (IANA)">
        {#snippet children(id)}
          <input
            {id}
            type="text"
            placeholder="e.g. America/New_York"
            bind:value={form.locDefaultTimezone}
          />
        {/snippet}
      </Field>
    </div>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={form.locReverseGeocode} />
      <span>Reverse-geocode coarse coordinates to city/region (cached)</span>
    </label>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void clearCachedServerLocationAction()}>
        Clear Cached Location
      </button>
    </div>
  </section>
</div>
