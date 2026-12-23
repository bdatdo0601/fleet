<script lang="ts">
  import { SETTINGS_GRID_CLS, type SettingsDraft } from "../../../lib/chat/settings";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Field from "../../Field.svelte";
  import { clearCachedServerLocationAction, testOpenRouterAction } from "./settingsActions";

  interface Props {
    active: boolean;
    draft: SettingsDraft;
    onNavigateTo: (hash: string) => void;
  }

  let { active, draft = $bindable(), onNavigateTo }: Props = $props();
</script>

<div class={`flex flex-col gap-3 min-w-0${active ? "" : " hidden"}`}>
  <section class={CARD_CLS}>
    <h4 class="m-0 text-[14px] font-semibold text-text mb-2">Core Assistant</h4>
    <div class="flex flex-col gap-1.5 min-w-0">
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={draft.enabled} />
        <span>Enable always-on scheduler</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={draft.zdr} />
        <span>Enforce OpenRouter Zero Data Retention (ZDR)</span>
      </label>
      <label class="flex items-center gap-2 text-[13px]">
        <input type="checkbox" bind:checked={draft.auto_approve} />
        <span>Auto-approve all tool calls &amp; frontier escalations (bypass HITL)</span>
      </label>
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">OpenRouter API</h4>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="OpenRouter API Key (blank = keep current)">
        {#snippet children(id)}
          <input
            {id}
            type="password"
            placeholder={draft.cfg.api_key_hint ? `Current: ${draft.cfg.api_key_hint}` : "sk-or-v1-..."}
            bind:value={draft.apiKey}
          />
        {/snippet}
      </Field>
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void testOpenRouterAction()}>
        Test Connection
      </button>
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Tool Plane Runtime</h4>
    <div class="text-xs text-text-soft">
      MCP servers, 1Password credentials, Sandbox &amp; Host ACLs, and Cedar approvals live under Agent → Tools.
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#agent/tools/integrations")}>
        MCP Integrations
      </button>
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#agent/tools/sandbox")}>
        Sandbox &amp; Host
      </button>
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#agent/tools/policy")}>
        Policy &amp; Approvals
      </button>
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Assistant Vault</h4>
    <Field
      label="Vault Directory Path on Lighthouse"
      hint={`Active: ${draft.cfg.effective_vault_path || ""} (plain Markdown folder; optional Obsidian Sync)`}
    >
      {#snippet children(id)}
        <input {id} type="text" placeholder={draft.cfg.effective_vault_path || ""} bind:value={draft.vault_path} />
      {/snippet}
    </Field>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => onNavigateTo("#agent/skills/memory")}>
        Open Observational Memory
      </button>
    </div>
  </section>

  <section class={`${CARD_CLS} flex flex-col gap-3`}>
    <h4 class="m-0 text-[14px] font-semibold text-text">Location &amp; Travel Defaults</h4>
    <div class="text-xs text-text-soft">
      Location sharing is opt-in per device. Used by Maps, Flights, and personal MCP tools.
    </div>
    <div class={SETTINGS_GRID_CLS}>
      <Field label="Precision">
        {#snippet children(id)}
          <select {id} bind:value={draft.location.precision}>
            <option value="coarse">Coarse (~1 km, recommended)</option>
            <option value="exact">Exact (~11 m)</option>
          </select>
        {/snippet}
      </Field>
      <Field label="Cache TTL (minutes)">
        {#snippet children(id)}
          <input {id} type="number" min="5" max="10080" bind:value={draft.location.ttl_minutes} />
        {/snippet}
      </Field>
      <Field label="Home City / Label (fallback)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. Boston, MA" bind:value={draft.location.home_label} />
        {/snippet}
      </Field>
      <Field label="Home Airports (IATA/ICAO, comma-separated)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. BOS or SFO, OAK, SJC" bind:value={draft.homeAirportsText} />
        {/snippet}
      </Field>
      <Field label="Default Timezone (IANA)">
        {#snippet children(id)}
          <input {id} type="text" placeholder="e.g. America/New_York" bind:value={draft.location.default_timezone} />
        {/snippet}
      </Field>
    </div>
    <label class="flex items-center gap-2 text-[13px]">
      <input type="checkbox" bind:checked={draft.location.reverse_geocode} />
      <span>Reverse-geocode coarse coordinates to city/region (cached)</span>
    </label>
    <div class="flex flex-wrap items-center gap-1.5">
      <button type="button" class="btn btn-sm" onclick={() => void clearCachedServerLocationAction()}>
        Clear Cached Location
      </button>
    </div>
  </section>
</div>
