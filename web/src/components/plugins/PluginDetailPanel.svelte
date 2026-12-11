<script lang="ts">
  import type {
    InstalledPlugin,
    PluginDetailTab,
    PluginDoctorEntry,
    PluginReleaseState,
  } from "../../lib/plugins";
  import { appStore } from "../../lib/stores/app.svelte";
  import { CODE_PRE_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Section from "../Section.svelte";
  import SubTabs from "../ui/SubTabs.svelte";
  import PluginConfigTab from "./PluginConfigTab.svelte";
  import PluginDetailOverview from "./PluginDetailOverview.svelte";
  import PluginLogsTab from "./PluginLogsTab.svelte";
  import PluginStoreTab from "./PluginStoreTab.svelte";

  interface Props {
    plugin: InstalledPlugin;
    release: PluginReleaseState | null;
    doctor: PluginDoctorEntry | null;
    edgeUrl: string | null;
    tlsDomain: string;
    activeTab: PluginDetailTab;
    doctorLoading: boolean;
    updating: boolean;
    restarting: boolean;
    onNavigate: (hash: string) => void;
    onRunDoctor: () => void;
    onSetupSecrets: (plugin: InstalledPlugin) => void;
    onRestart: (name: string) => void;
    onUpdate: (name: string) => void;
    onRemove: (name: string) => void;
  }

  let {
    plugin,
    release,
    doctor,
    edgeUrl,
    tlsDomain,
    activeTab,
    doctorLoading,
    updating,
    restarting,
    onNavigate,
    onRunDoctor,
    onSetupSecrets,
    onRestart,
    onUpdate,
    onRemove,
  }: Props = $props();

  const collectionsConfig = $derived(plugin.manifest.storage?.collections || {});
  const hasConfig = $derived(Boolean(plugin.manifest.config?.schema));
  const hasStorage = $derived(Object.keys(collectionsConfig).length > 0);
  const hasService = $derived(Boolean(plugin.manifest.service?.command?.length));

  const detailTabs = $derived.by(() => {
    const tabs: { id: PluginDetailTab; label: string }[] = [
      { id: "overview", label: "Overview" },
    ];

    if (appStore.isAdmin && hasConfig) {
      tabs.push({ id: "config", label: "Config" });
    }

    if (appStore.isAdmin && hasStorage) {
      tabs.push({ id: "store", label: "Data Store" });
    }

    if (appStore.isAdmin && hasService) {
      tabs.push({ id: "logs", label: "Logs" });
    }

    tabs.push({ id: "manifest", label: "Manifest" });

    return tabs;
  });

  const safeTab = $derived<PluginDetailTab>(
    detailTabs.some((t) => t.id === activeTab) ? activeTab : "overview",
  );

  const docBadge = $derived(
    !doctor
      ? {
          text: doctorLoading ? "checking…" : "unchecked",
          variant: "neutral" as const,
        }
      : doctor.healthy
        ? { text: "healthy", variant: "ok" as const }
        : { text: "unhealthy", variant: "danger" as const },
  );

  const manifestJson = $derived(JSON.stringify(plugin.manifest, null, 2));
</script>

<div class="mb-3 flex flex-wrap items-center justify-between gap-2">
  <a
    href="#plugins"
    class="btn btn-sm"
    onclick={(ev) => {
      ev.preventDefault();
      onNavigate("#plugins");
    }}
  >
    ← All Plugins
  </a>

  <div class="flex flex-wrap items-center gap-1.5">
    <button
      type="button"
      class="btn btn-sm"
      disabled={doctorLoading}
      onclick={onRunDoctor}
    >
      {doctorLoading ? "Checking…" : "Run Doctor"}
    </button>

    {#if appStore.isAdmin}
      {#if plugin.manifest.secrets}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onSetupSecrets(plugin)}
        >
          Setup Secrets
        </button>
      {/if}
      {#if hasService}
        <button
          type="button"
          class="btn btn-sm"
          disabled={restarting}
          onclick={() => onRestart(plugin.manifest.name)}
        >
          {restarting ? "Restarting…" : "Restart"}
        </button>
      {/if}
      {#if plugin.manifest.source}
        <button
          type="button"
          class="btn btn-sm"
          disabled={updating}
          onclick={() => onUpdate(plugin.manifest.name)}
        >
          {updating ? "Updating…" : "Update"}
        </button>
      {/if}
      <button
        type="button"
        class="btn btn-sm btn-danger"
        onclick={() => onRemove(plugin.manifest.name)}
      >
        Remove
      </button>
    {/if}
  </div>
</div>

<Section
  title={plugin.manifest.name}
  subtitle={plugin.manifest.description || `Installed in ${plugin.dir}`}
>
  {#snippet actions()}
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge text={`v${plugin.manifest.version}`} variant="neutral" />
      <Badge text={docBadge.text} variant={docBadge.variant} />
      {#if edgeUrl}
        <a href={edgeUrl} target="_blank" rel="noopener noreferrer" class="badge badge-info">
          {plugin.manifest.edge?.subdomain}.{tlsDomain}
        </a>
      {/if}
    </div>
  {/snippet}

  <SubTabs
    tabs={detailTabs}
    active={safeTab}
    ariaLabel="Plugin detail tabs"
    onSelect={(next) => {
      const base = `#plugins/${encodeURIComponent(plugin.manifest.name)}`;
      onNavigate(next === "overview" ? base : `${base}/${next}`);
    }}
  />

  {#if safeTab === "overview"}
    <PluginDetailOverview {plugin} {release} {doctor} {edgeUrl} {onNavigate} />
  {:else if safeTab === "config"}
    <PluginConfigTab pluginName={plugin.manifest.name} />
  {:else if safeTab === "store"}
    <PluginStoreTab pluginName={plugin.manifest.name} {collectionsConfig} />
  {:else if safeTab === "logs"}
    <PluginLogsTab pluginName={plugin.manifest.name} />
  {:else}
    <div class="rounded-[12px] border border-border-subtle bg-surface p-4 shadow-card">
      <div class="mb-2.5 flex items-center justify-between gap-2">
        <h3 class="m-0 text-[14px] font-semibold text-text">manifest.json</h3>
        <CopyButton text={manifestJson} />
      </div>
      <pre class={CODE_PRE_CLS}>{manifestJson}</pre>
    </div>
  {/if}
</Section>
