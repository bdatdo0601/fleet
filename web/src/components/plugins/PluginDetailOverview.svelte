<script lang="ts">
  import { relTime } from "../../lib/api";
  import type { InstalledPlugin, PluginDoctorEntry, PluginReleaseState } from "../../lib/plugins";
  import { TABLE_CLS, TABLE_TD_CLS, TABLE_TH_CLS, TABLE_TR_CLS, TABLE_WRAP_CLS, TBODY_CLS, THEAD_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Card from "../ui/Card.svelte";
  import KeyValueList, { type KeyValueItem } from "../ui/KeyValueList.svelte";

  interface Props {
    plugin: InstalledPlugin;
    release: PluginReleaseState | null;
    doctor: PluginDoctorEntry | null;
    edgeUrl: string | null;
  }

  let { plugin, release, doctor, edgeUrl }: Props = $props();

  const manifest = $derived(plugin.manifest);
  const service = $derived(manifest.service);
  const envEntries = $derived(service?.env ? Object.entries(service.env) : []);
  const secretFields = $derived(manifest.secrets?.fields || []);

  const serviceItems = $derived<KeyValueItem[]>([
    { label: "Upstream", value: service?.upstream || "-", mono: true },
    { label: "Health Path", value: service?.health || "-", mono: true },
    {
      label: "Command",
      value: service?.command?.length ? service.command.join(" ") : "-",
      mono: true,
    },
    { label: "Health URL", value: doctor?.health_url || "-", mono: true },
    {
      label: "Doctor Status",
      value: doctor
        ? `${doctor.healthy ? "Healthy" : "Unhealthy"}${doctor.status_code ? ` (HTTP ${doctor.status_code})` : ""}`
        : "Not checked",
    },
    ...(doctor?.error ? [{ label: "Health Error", value: doctor.error }] : []),
  ]);

  const edgeItems = $derived<KeyValueItem[]>([
    { label: "Subdomain", value: manifest.edge?.subdomain || "-", mono: true },
    { label: "Exposure", value: manifest.edge?.exposure || "-", mono: true },
    {
      label: "Frame Ancestors",
      value: manifest.edge?.frame_ancestors?.length
        ? manifest.edge.frame_ancestors.join(", ")
        : "-",
      mono: true,
    },
  ]);

  const releaseItems = $derived<KeyValueItem[]>([
    { label: "Source", value: manifest.source || release?.source || "-", mono: true },
    {
      label: "Auto-Update",
      value: manifest.source ? (manifest.auto_update === false ? "disabled" : "enabled") : "-",
    },
    { label: "Release Tag", value: release?.tag || doctor?.release_tag || "-", mono: true },
    { label: "Asset", value: release?.asset_name || "-", mono: true },
    {
      label: "SHA-256",
      value: release?.sha256 ? `${release.sha256.slice(0, 16)}…` : "-",
      mono: true,
    },
    {
      label: "Installed",
      value: release?.installed_at ? relTime(release.installed_at) : "-",
    },
    {
      label: "Last Checked",
      value: release?.checked_at ? relTime(release.checked_at) : "-",
    },
  ]);

  const integrationItems = $derived<KeyValueItem[]>([
    {
      label: "Capabilities",
      value: manifest.capabilities?.length ? manifest.capabilities.join(", ") : "-",
      mono: true,
    },
    { label: "MCP URL", value: manifest.mcp?.url || "-", mono: true },
    { label: "MCP Transport", value: manifest.mcp?.transport || "-", mono: true },
    { label: "MCP Exposure", value: manifest.mcp?.exposure || "-", mono: true },
    { label: "MCP Load Mode", value: manifest.mcp?.load_mode || "-", mono: true },
    { label: "MCP Approval Policy", value: manifest.mcp?.approval_policy || "-", mono: true },
    {
      label: "MCP Tags",
      value: manifest.mcp?.tags?.length ? manifest.mcp.tags.join(", ") : "-",
    },
    ...(manifest.mcp_servers?.length
      ? [
          {
            label: "Extra MCP Servers",
            value: manifest.mcp_servers
              .map(
                (s) =>
                  `${s.name} (${s.exposure || "personal_devices"}${s.load_mode ? `, ${s.load_mode}` : ""})`
              )
              .join(", "),
            mono: true,
          },
        ]
      : []),
    { label: "Events Prefix", value: manifest.events?.emits_prefix || "-", mono: true },
    {
      label: "Subscribes",
      value: manifest.events?.subscribes?.length ? manifest.events.subscribes.join(", ") : "-",
      mono: true,
    },
    {
      label: "Stream Sources",
      value: manifest.events?.stream_sources?.length
        ? manifest.events.stream_sources.map((s) => `${s.name} (${s.url})`).join(", ")
        : "-",
      mono: true,
    },
    { label: "Webhook", value: manifest.events?.webhook || "-", mono: true },
    {
      label: "Conversation",
      value: manifest.conversation
        ? `${manifest.conversation.provider}${manifest.conversation.read_tool ? ` (${manifest.conversation.read_tool})` : ""}`
        : "-",
      mono: true,
    },
    {
      label: "Skills",
      value: manifest.skills?.length ? manifest.skills.join(", ") : "-",
      mono: true,
    },
    {
      label: "AWS Stack",
      value: manifest.aws?.stack_name
        ? `${manifest.aws.stack_name}${manifest.aws.region ? ` (${manifest.aws.region})` : ""}`
        : "-",
      mono: true,
    },
  ]);
</script>

<div class="grid grid-cols-2 gap-3.5 max-lg:grid-cols-1 [&>*]:min-w-0">
  <Card>
    <div class="mb-2.5 flex items-center justify-between gap-2">
      <h3 class="m-0 text-[14px] font-semibold text-text">Service &amp; Health</h3>
      {#if doctor}
        <Badge
          text={doctor.healthy ? "healthy" : "unhealthy"}
          variant={doctor.healthy ? "ok" : "danger"}
        />
      {/if}
    </div>
    <KeyValueList items={serviceItems} />

    {#if envEntries.length > 0}
      <div class="mt-3 border-t border-border-subtle pt-2.5">
        <div class="mb-1.5 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
          Environment Variables
        </div>
        <div class={TABLE_WRAP_CLS}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr class={TABLE_TR_CLS}>
                <th class={TABLE_TH_CLS}>Key</th>
                <th class={TABLE_TH_CLS}>Value</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each envEntries as [k, v] (k)}
                <tr class={TABLE_TR_CLS}>
                  <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Key">{k}</td>
                  <td class={`${TABLE_TD_CLS} font-mono text-[12px] break-all`} data-label="Value">{v}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </div>
    {/if}
  </Card>

  <Card>
    <div class="mb-2.5 flex items-center justify-between gap-2">
      <h3 class="m-0 text-[14px] font-semibold text-text">Edge &amp; Exposure</h3>
      {#if edgeUrl}
        <a
          href={edgeUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="btn btn-sm"
        >
          Open Edge URL
        </a>
      {/if}
    </div>
    <KeyValueList items={edgeItems} />
    {#if edgeUrl}
      <div class="mt-2.5 text-xs">
        <span class="text-text-soft">URL:</span>
        <a href={edgeUrl} target="_blank" rel="noopener noreferrer" class="font-mono break-all">
          {edgeUrl}
        </a>
      </div>
    {/if}
  </Card>

  <Card>
    <h3 class="mt-0 mb-2.5 text-[14px] font-semibold text-text">Release &amp; Updates</h3>
    <KeyValueList items={releaseItems} />
  </Card>

  <Card>
    <h3 class="mt-0 mb-2.5 text-[14px] font-semibold text-text">Integrations</h3>
    <KeyValueList items={integrationItems} />
  </Card>
</div>

{#if manifest.secrets}
  <Card className="mt-3.5">
    <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
      <h3 class="m-0 text-[14px] font-semibold text-text">Secrets Schema</h3>
      <div class="flex flex-wrap items-center gap-1.5 font-mono text-xs text-text-muted">
        <span>vault: {manifest.secrets.vault || "FleetAgent"}</span>
        <span>·</span>
        <span>item: {manifest.secrets.item || `plugin-${manifest.name}`}</span>
        {#if manifest.secrets.profiles?.length}
          <span>·</span>
          <span>profiles: {manifest.secrets.profiles.join(", ")}</span>
        {/if}
      </div>
    </div>

    {#if secretFields.length === 0}
      <div class="text-xs text-text-soft">No secret fields declared.</div>
    {:else}
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr class={TABLE_TR_CLS}>
              <th class={TABLE_TH_CLS}>Field</th>
              <th class={TABLE_TH_CLS}>Env</th>
              <th class={TABLE_TH_CLS}>Required</th>
              <th class={TABLE_TH_CLS}>Generate</th>
              <th class={TABLE_TH_CLS}>Provider</th>
              <th class={TABLE_TH_CLS}>Description</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each secretFields as sf (sf.field)}
              <tr class={TABLE_TR_CLS}>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Field">{sf.field}</td>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Env">{sf.env}</td>
                <td class={TABLE_TD_CLS} data-label="Required">{sf.required ? "yes" : "no"}</td>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Generate">{sf.generate || "-"}</td>
                <td class={`${TABLE_TD_CLS} font-mono text-[12px]`} data-label="Provider">{sf.provider || "-"}</td>
                <td class={TABLE_TD_CLS} data-label="Description">{sf.description || "-"}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Card>
{/if}
